"""Plan, run and report release calibration against recorded MI300X dispatches."""

import argparse
import gzip
import json
import math
import re
import shutil
import sqlite3
import subprocess
import time
from contextlib import closing
from datetime import UTC, datetime
from functools import partial
from pathlib import Path

import report_db
from benchmark_names import canonical_name

BUDGET_SECONDS = 5.5 * 60 * 60
# Database retries end before the 360-minute job timeout, leaving time for
# setup before the first series starts.
WRITE_DEADLINE_SECONDS = 345 * 60
# A series with at most this many cases shares a job with other small series of
# its sample. The small series of a sample are dealt to this many jobs.
SMALL_SERIES_CASES = 4
# The count is coprime with the 140-series period of the strided_read strides and
# cache policies, so that each batch gets the full mix.
BATCHES_PER_SAMPLE = 19
# GitHub's limit for one matrix.
MAX_JOBS = 256
MAX_PARALLEL = 40
MAX_SMALL_SERIES_PER_JOB = 64
# Cases skipped after the budget expired share writes of about this many points,
# so that the job can record them all before the write deadline.
SKIPPED_WRITE_POINTS = 500
LOG_TAIL_LINES = 50
LOG_TAIL_BYTES = 64 * 1024
SERIES_BUDGET_SKIP_REASON = "Series budget expired before this configuration started."
# cr.observations.reason holds at most this many UTF-8 bytes.
REASON_BYTES = 1000
RUN_KEY = re.compile(r"[A-Za-z0-9_-][A-Za-z0-9._-]{0,199}")
SITE_URL = "https://sarchlab-calibration-report.netlify.app/?run="
# One logical hardware baseline. Source files retain collection-specific provenance.
BASELINE_VERSION = "v1.2"
ORIGINAL_SOURCES = (
    "mi300x-v1.2.json.gz",
    "mi300x-code-fetch-latency.json.gz",
    "mi300x-loop-kernels.json.gz",
    "mi300x-strided-access.json.gz",
    "mi300x-vector-pointer-chase.json.gz",
    "mi300x-vector-memory.json.gz",
    "mi300x-global-memory-concurrency.json.gz",
    "mi300x-cu-issue.json.gz",
    "mi300x-loop-wait-layout.json.gz",
    "mi300x-empty-kernel.json.gz",
)
WARMED_REPLACEMENTS = {
    "mi300x-strided-access.json.gz": "mi300x-strided-access-warmed.json.gz",
    "mi300x-vector-memory.json.gz": "mi300x-vector-memory-warmed.json.gz",
    "mi300x-global-memory-concurrency.json.gz": "mi300x-global-memory-concurrency-warmed.json.gz",
    "mi300x-cu-issue.json.gz": "mi300x-cu-issue-warmed.json.gz",
}
BASELINE_SOURCES = {
    "v1.2-original": ORIGINAL_SOURCES,
    "v1.2": tuple(WARMED_REPLACEMENTS.get(name, name) for name in ORIGINAL_SOURCES)
    + ("mi300x-wide-memory.json.gz", "mi300x-xcd-line-handoff-consumers.json.gz"),
}


def reference_paths(version):
    return [Path(__file__).parent / name for name in BASELINE_SOURCES[version]]


REFERENCES = reference_paths(BASELINE_VERSION)
HARDWARE_VALUE_NAME = f"MI300X {BASELINE_VERSION} kernel time (median)"
# The report groups, by the kind that the reference gives each series. The
# report's accuracy summary covers the headline group by default.
GROUPS = {
    "micro": {"name": "Micro benchmarks"},
    "full": {"name": "Full benchmarks", "headline": True},
}
COMMON = [
    "-arch=cdna3",
    "-gpu=mi300x",
    "-timing",
    "-kernel-only-tracing",
    "-verify",
    "-disable-rtm",
    "-report-kernel-dispatches",
    "-metric-file-name=timing",
]
UNITS = {
    "loop_head_offset": "B",
    "array_bytes": "B",
    "payload_bytes": "B",
    "payload_kib": "KiB",
    "instruction_stride_bytes": "B",
    "group_stride_bytes": "B",
    "buffer_size_mb": "MiB",
    "cacheline_bytes": "B",
    "lane_stride_bytes": "B",
    "grid_spacing": "Å",
    "amb_temp": "°C",
}


def read_reference(paths):
    # A series is identified by its position, so the order of the files and of
    # the series within each file must stay stable.
    series = []
    for path in paths:
        with gzip.open(path, "rt") as file:
            series += json.load(file)["series"]
    kinds = {}
    for row in series:
        row["benchmark"] = canonical_name(row["benchmark"])
        row["sample"] = canonical_name(row["sample"])
        bench, kind = row["benchmark"], row.get("kind")
        if kind not in GROUPS:
            raise ValueError(f"A series of {bench} has kind {kind!r}, not one of {list(GROUPS)}")
        if kinds.setdefault(bench, kind) != kind:
            raise ValueError(f"{bench} mixes kinds")
    return {"series": series}


def matrix_rows(reference, benchmark):
    benchmark = canonical_name(benchmark)
    rows = [
        {"id": i, "benchmark": row["benchmark"], "sample": row["sample"]}
        for i, row in enumerate(reference["series"])
        if not benchmark or row["benchmark"] == benchmark
    ]
    if not rows:
        raise ValueError("No matching calibration jobs")
    for row in rows:
        if not all(
            re.fullmatch(r"[a-z][a-z0-9_]*", row[key])
            for key in ("sample", "benchmark")
        ):
            raise ValueError(f"Invalid benchmark or sample path for series {row['id']}")
    return rows


def matrix_jobs(reference, benchmark):
    """Group the selected series into the entries of one GitHub matrix."""
    groups, small = [], {}
    for row in matrix_rows(reference, benchmark):
        if len(reference["series"][row["id"]]["cases"]) <= SMALL_SERIES_CASES:
            small.setdefault(row["sample"], []).append(row)
        else:
            groups.append([row])
    for rows in small.values():
        count = min(len(rows), max(BATCHES_PER_SAMPLE, math.ceil(len(rows) / MAX_SMALL_SERIES_PER_JOB)))
        groups += [rows[i::count] for i in range(count)]
    jobs = []
    for rows in groups:
        first = rows[0]["id"]
        ids = f"series {first}" if len(rows) == 1 else f"{len(rows)} series from {first}"
        jobs.append({
            "name": f"{', '.join(sorted({row['benchmark'] for row in rows}))} ({ids})",
            "sample": rows[0]["sample"],
            "series": " ".join(str(row["id"]) for row in rows),
        })
    return jobs


def matrix_batches(jobs):
    """Spread jobs across legal Actions matrices sharing the run's runner budget."""
    count = math.ceil(len(jobs) / MAX_JOBS)
    if not 1 <= count <= MAX_PARALLEL:
        raise ValueError(f"Cannot schedule {len(jobs)} calibration jobs")
    parallel, extra = divmod(MAX_PARALLEL, count)
    return [{"jobs": jobs[i::count], "parallel": parallel + (i < extra)}
            for i in range(count)]


def timestamp():
    return datetime.now(UTC).isoformat(timespec="seconds")


def simulated_launches(path):
    if not path.is_file():
        return []
    with closing(sqlite3.connect(path.resolve().as_uri() + "?mode=ro", uri=True)) as db:
        locations = db.execute(
            "SELECT DISTINCT Location FROM mgpusim_kernel_dispatches"
        ).fetchall()
        if len(locations) != 1:
            return []
        return db.execute(
            """SELECT Kernel, GridX, GridY, GridZ, GroupX, GroupY, GroupZ,
                      (EndPS - StartPS) / 1000.0
               FROM mgpusim_kernel_dispatches ORDER BY StartPS, TaskID"""
        ).fetchall()


def run_case(binary, case, directory, remaining):
    directory.mkdir()
    with (directory / "stdout.log").open("w+") as log:
        try:
            process = subprocess.run(
                [str(binary), *COMMON, *case["args"]],
                cwd=directory,
                stdout=log,
                stderr=subprocess.STDOUT,
                timeout=remaining,
                check=False,
            )
        except subprocess.TimeoutExpired:
            return {
                "status": "timeout",
                "reason": "Series budget expired during this configuration.",
            }
        try:
            launches = simulated_launches(directory / "timing.sqlite3")
        except sqlite3.Error:
            launches = []
        if process.returncode == 0 and launches:
            return {"status": "complete", "launches": launches}
        log.seek(0)
        reason = next((line.strip() for line in log if line.startswith("panic:")), None)
        if (
            reason
            and re.match(r"panic: Benchmark\[\d+\]:", reason)
            and (
                re.search(
                    r"\b(mismatch(?:es)?|verif(?:ication|ied))\b", reason, re.IGNORECASE
                )
                or ("expected" in reason.lower() and "got" in reason.lower())
            )
        ):
            return {
                "status": "verification_failed",
                "reason": reason,
                "launches": launches,
            }
        return {
            "status": "failed",
            "reason": reason
            or f"No usable dispatch trace (exit {process.returncode}).",
        }


def kernel_names(rows):
    names = sorted({row[0] for row in rows})
    if not names:
        return {}
    process = subprocess.run(
        ["c++filt"],
        input="".join(name.removesuffix(".kd") + "\n" for name in names),
        text=True,
        capture_output=True,
        check=True,
    )
    return dict(zip(names, process.stdout.splitlines(), strict=True))


def base_kernel_name(name):
    # ROCprof includes a signature for C symbols that have no mangled signature.
    return name.removesuffix(".kd").split("(", 1)[0].removeprefix("void ").strip()


def same_kernel(hardware, simulated):
    if "(" in hardware and "(" in simulated:
        return hardware.removeprefix("void ") == simulated.removeprefix("void ")
    return base_kernel_name(hardware) == base_kernel_name(simulated)


# Names verified against each measured workload. ROCprof retains C++ namespaces
# for CFD/LBM and records the historical global strided-load symbol.
KERNEL_ALIASES = {
    "strided_read": {"strided_access": "byte_load_coalescing"},
    "altis_cfd": {
        "compute_step_factor_kernel": "cfd_device::compute_step_factor_kernel",
        "compute_flux_kernel": "cfd_device::compute_flux_kernel",
        "rk_update_kernel": "cfd_device::rk_update_kernel",
    },
    "parboil_lbm": {"lbm_collide_stream_kernel": "lbm::lbm_collide_stream_kernel"},
}


def same_dispatch(hardware, simulated, demangled, *, benchmark=""):
    simulated_name = demangled[simulated[0]]
    matches = same_kernel(hardware[0], simulated_name) or (
        KERNEL_ALIASES.get(benchmark, {}).get(simulated_name) == base_kernel_name(hardware[0])
    )
    return matches and list(simulated[1:-1]) == hardware[1:-1]


def cfd_launch_groups(cases):
    # CFD records ten timesteps, each with a copy, a factor calculation, and
    # three Runge–Kutta stages. Validate the whole hardware series before
    # labelling it so that labels are known before any simulation runs.
    stage = ("cfd_device::compute_flux_kernel", "cfd_device::rk_update_kernel")
    step = ("copy_variables_kernel", "cfd_device::compute_step_factor_kernel") + stage * 3
    aliases = KERNEL_ALIASES["altis_cfd"]
    for case in cases:
        hardware = case["launches"]
        names = (base_kernel_name(row[0]) for row in hardware)
        if tuple(aliases.get(name, name) for name in names) != step * 10:
            return ()
        if any(row[1:-1] != hardware[0][1:-1] for row in hardware):
            return ()

    # Keep observed first-timestep effects separate and group the similar
    # stage 1 and 2 timings in the MI300X reference.
    steady = (
        "copy",
        "step_factor",
        "flux_stage_0",
        "update_stage_0",
        "flux_stages_1_2",
        "update_stages_1_2",
        "flux_stages_1_2",
        "update_stages_1_2",
    )
    first = ("copy_first", "step_factor_first", "flux_stage_0_first", *steady[3:])
    return first + steady * 9


ITERATIVE_LAUNCH_PATTERNS = {
    "parboil_lbm": ("num_timesteps", ("lbm::lbm_collide_stream_kernel",)),
    "polybench_fdtd2d": (
        "tmax", ("fdtd_update_ex", "fdtd_update_ey", "fdtd_update_hz"),
    ),
    "polybench_jacobi2d": ("tsteps", ("jacobi2d_kernel", "jacobi2d_copy_kernel")),
}


def iterative_launch_groups(series):
    benchmark = series["benchmark"]
    parameters = series["parameters"]
    tail = False
    if benchmark == "rodinia_pathfinder":
        rows = parameters.get("rows")
        height = parameters.get("pyramid_height")
        if type(rows) is not int or type(height) is not int or rows < 2 or height < 1:
            return ()
        steps, remainder = divmod(rows - 1, height)
        tail = remainder != 0
        count = steps + tail
        kernels = ("dynproc_kernel",)
    else:
        step_count, kernels = ITERATIVE_LAUNCH_PATTERNS[benchmark]
        count = parameters.get(step_count)

    if type(count) is not int or count < 2:
        return ()

    expected = kernels * count
    phases = len(kernels)
    aliases = KERNEL_ALIASES.get(benchmark, {})
    for case in series["cases"]:
        hardware = case["launches"]
        names = (base_kernel_name(row[0]) for row in hardware)
        if tuple(aliases.get(name, name) for name in names) != expected:
            return ()
        if any(row[1:-1] != hardware[i % phases][1:-1] for i, row in enumerate(hardware)):
            return ()

    labels = tuple(kernel.rsplit("::", 1)[-1] for kernel in kernels)
    groups = tuple(f"{label}_first" for label in labels) + labels * (count - 1)
    if tail:
        groups = groups[:-1] + (f"{labels[0]}_tail",)
    return groups


def launch_groups(series):
    # Labels depend only on the hardware reference, so they are known before
    # any simulation runs.
    benchmark = series["benchmark"]
    if benchmark == "altis_cfd":
        return cfd_launch_groups(series["cases"])
    if benchmark == "rodinia_pathfinder" or benchmark in ITERATIVE_LAUNCH_PATTERNS:
        return iterative_launch_groups(series)
    return None


def series_launch_groups(series, definition):
    return launch_groups(series) if "launch_group" in definition["params"] else ()


def run_key(tag, run_id):
    key = f"mgpusim-mi300x-{tag}" if tag else f"mgpusim-mi300x-preview-{run_id}"
    if not RUN_KEY.fullmatch(key):
        raise ValueError(f"Invalid calibration report run key {key!r}")
    return key


def report_header(version, revision):
    return {
        "title": f"MGPUSim {version} MI300X calibration",
        "description": f"Simulation commit {revision}. Each chart compares one dispatch "
        "with its median timing on an MI300X.",
        "live": True,  # Required by the schema; the database derives it from the run state.
        "groups": GROUPS,
    }


def benchmark_definitions(series_list):
    benchmarks = {}
    for series in series_list:
        bench, axis, fixed = series["benchmark"], series["axis"], series["parameters"]
        # A case may add parameters of its own to those of its series.
        varied = (key for case in series["cases"] for key in case.get("parameters", {}))
        params = {
            key: {"unit": UNITS.get(key, "")} for key in (axis, "launch", *fixed, *varied)
        }
        definition = benchmarks.setdefault(
            bench,
            {
                "scaling_param": axis,
                "params": params,
                "values": {
                    "mi300x": {
                        "name": HARDWARE_VALUE_NAME,
                        "unit": "ns",
                        "role": "hardware_measurement",
                    },
                    "mgpusim": {
                        "name": "MGPUSim kernel time",
                        "unit": "ns",
                        "role": "simulator_output",
                    },
                },
            },
        )
        definition["params"].update(params)
    # Parameters are declared per benchmark. Keep every series of a benchmark
    # ungrouped if any of its reference traces is inconsistent.
    grouped = {}
    for series in series_list:
        groups = launch_groups(series)
        if groups is not None:
            bench = series["benchmark"]
            grouped[bench] = grouped.get(bench, True) and bool(groups)
    for bench, declared in grouped.items():
        if declared:
            benchmarks[bench]["params"]["launch_group"] = {"unit": ""}
    return benchmarks


def point_count(series_list):
    # case_points writes one point per hardware launch.
    return sum(len(case["launches"]) for series in series_list for case in series["cases"])


def queued_progress(series_list):
    total = sum(len(series["cases"]) for series in series_list)
    now = timestamp()
    return {
        "started_at": now,
        "updated_at": now,
        "total": total,
        "running": 0,
        "queued": total,
        "completed": 0,
        "unsuccessful": 0,
        "points": point_count(series_list),
    }


def paired_timings(bench, hardware, simulated, demangled):
    # Hardware times only the second dispatch. A vector trace containing
    # just the primer is indistinguishable from one containing just the chase.
    paired = [None] * len(hardware)
    chase_kernels = {
        "pointer_chasing_scalar": "pointer_chase_kernel",
        "pointer_chasing_vector": "vector_pointer_chase_kernel",
    }
    if (
        bench in chase_kernels
        and len(hardware) == 1
        and len(simulated) == 2
        and base_kernel_name(hardware[0][0]) == chase_kernels[bench]
        and same_dispatch(hardware[0], simulated[0], demangled)
    ):
        simulated = simulated[1:]
    elif bench == "pointer_chasing_vector":
        return paired
    if len(simulated) == len(hardware):
        for index, (real, sim) in enumerate(zip(hardware, simulated)):
            if (
                same_dispatch(real, sim, demangled, benchmark=bench)
                and math.isfinite(sim[-1])
                and sim[-1] > 0
            ):
                paired[index] = sim[-1]
    return paired


def bounded_reason(reason):
    data = reason.encode()
    if len(data) <= REASON_BYTES:
        return reason
    ellipsis = "…"
    kept = data[:REASON_BYTES - len(ellipsis.encode())].decode(errors="ignore")
    return kept + ellipsis


def case_points(series, case, result, launch_groups=()):
    bench, fixed, state = series["benchmark"], series["parameters"], result["status"]
    hardware = case["launches"]
    simulated = result.get("launches", [])
    paired = paired_timings(bench, hardware, simulated, kernel_names(simulated))
    points = []
    for index, real in enumerate(hardware):
        point = {
            "benchmark": bench,
            "group": series["kind"],
            "x": case["x"],
            "non_scaling_params": {
                "launch": f"#{index + 1} {base_kernel_name(real[0])}",
                **fixed,
                **case.get("parameters", {}),
            },
            "values": {"mi300x": real[-1], "mgpusim": paired[index]},
        }
        if launch_groups:
            point["non_scaling_params"]["launch_group"] = launch_groups[index]
        if state == "complete" and paired[index] is None:
            point["statuses"] = {
                "mgpusim": {
                    "state": "unsupported",
                    "reason": "Hardware and simulated kernel names, order or launch geometry differ.",
                }
            }
        elif state != "complete":
            status = {"state": state, "reason": bounded_reason(result["reason"])}
            if state == "unsupported" and status["reason"] == SERIES_BUDGET_SKIP_REASON:
                status["symbol"] = "↷"
            point["statuses"] = {"mgpusim": status}
        points.append(point)
    return points


def log_tail(path):
    with path.open("rb") as file:
        file.seek(max(path.stat().st_size - LOG_TAIL_BYTES, 0))
        lines = file.read().decode(errors="replace").splitlines()
    return "\n".join(lines[-LOG_TAIL_LINES:])


def report_case(series_id, case, result, points, log):
    """Print the status of a case and, unless it is complete, why."""
    line = f"series {series_id}, x={case['x']}: {result['status']}"
    reason = result.get("reason") or next(
        (point["statuses"]["mgpusim"]["reason"] for point in points if "statuses" in point), None
    )
    print(f"{line}: {reason}" if reason else line, flush=True)
    if reason and log.is_file():
        print(log_tail(log), flush=True)


def run_series(series_list, binary, output, key, launch_groups, budget=BUDGET_SECONDS, start=None):
    """Run the cases of every series, given by ID, within one budget."""
    start = time.monotonic() if start is None else start
    deadline = start + budget
    write = partial(report_db.put_points, key, deadline=start + WRITE_DEADLINE_SECONDS)
    skipped = []
    for series_id, series in series_list.items():
        directory = output / str(series_id)
        directory.mkdir(parents=True)
        for case in sorted(series["cases"], key=lambda case: case["x"]):
            case_directory = directory / str(case["case"])
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                result = {
                    "status": "unsupported",
                    "reason": SERIES_BUDGET_SKIP_REASON,
                }
            else:
                result = run_case(binary.resolve(), case, case_directory, remaining)
            points = case_points(series, case, result, launch_groups[series_id])
            report_case(series_id, case, result, points, case_directory / "stdout.log")
            if remaining > 0:
                shutil.rmtree(case_directory)
                write(points)
                continue
            # The budget stays expired, so every later case is skipped too.
            if skipped and len(skipped) + len(points) > SKIPPED_WRITE_POINTS:
                write(skipped)
                skipped = []
            skipped = skipped + points
    if skipped:
        write(skipped)


def plan(reference, args):
    report_db.dsn()  # Fail before any work when the secret is missing.
    key = run_key(args.tag, args.run_id)
    jobs = matrix_jobs(reference, args.benchmark)
    rows = matrix_rows(reference, args.benchmark)
    series_list = [reference["series"][row["id"]] for row in rows]
    report_db.open_run(
        key,
        report_header(args.version, args.revision),
        benchmark_definitions(series_list),
        queued_progress(series_list),
    )
    print(f"run_key={key}")
    print(f"url={SITE_URL}{key}")
    print("batches=" + json.dumps(matrix_batches(jobs), separators=(",", ":")))


def sweep(reference, args):
    start = time.monotonic()
    series_list = {i: reference["series"][i] for i in args.series}
    names = {series["benchmark"] for series in series_list.values()}
    # Every series of a benchmark declares the same definition.
    benchmarks = benchmark_definitions(
        [peer for peer in reference["series"] if peer["benchmark"] in names]
    )
    # Reopens the run if it was marked failed and a failed job is re-run.
    report_db.open_run(
        args.run_key,
        report_header(args.version, args.revision),
        benchmarks,
        queued_progress(list(series_list.values())),
        deadline=start + WRITE_DEADLINE_SECONDS,
    )
    labels = {
        i: series_launch_groups(series, benchmarks[series["benchmark"]])
        for i, series in series_list.items()
    }
    run_series(series_list, args.binary, args.output, args.run_key, labels, start=start)


def finalize(reference, args):
    state = "completed" if args.sweep_result == "success" else "failed"
    # Keeps the progress that plan declared; the report counts the stored points.
    report_db.finish_run(args.run_key, state, None)
    print(state)


def series_ids(text):
    return [int(number) for number in text.split()]


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument(
        "--reference",
        type=Path,
        action="append",
        help="reference file; repeat to append the series of further files "
        "(default: every checked-in reference)",
    )
    sub = p.add_subparsers(dest="command", required=True)
    plan_parser = sub.add_parser("plan")
    plan_parser.set_defaults(function=plan)
    plan_parser.add_argument("--benchmark")
    plan_parser.add_argument("--tag", default="")
    plan_parser.add_argument("--run-id", required=True)
    run = sub.add_parser("run")
    run.set_defaults(function=sweep)
    run.add_argument("series", type=series_ids, help="space-separated series IDs")
    run.add_argument("binary", type=Path)
    run.add_argument("output", type=Path)
    run.add_argument("--run-key", required=True)
    for parser in (plan_parser, run):
        parser.add_argument("--version", required=True)
        parser.add_argument("--revision", required=True)
    final = sub.add_parser("finalize")
    final.set_defaults(function=finalize)
    final.add_argument("--run-key", required=True)
    final.add_argument("--sweep-result", required=True)
    args = p.parse_args()
    args.function(read_reference(args.reference or REFERENCES), args)


if __name__ == "__main__":
    main()
