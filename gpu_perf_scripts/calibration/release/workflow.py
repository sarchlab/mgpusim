"""Plan, run and report release calibration against recorded hardware dispatches."""

import argparse
import gzip
import hashlib
import json
import math
import re
import shutil
import signal
import sqlite3
import subprocess
import time
import zlib
from contextlib import closing
from datetime import UTC, datetime
from functools import partial
from pathlib import Path

import empty_streams
import wave_reference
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
# These samples completed all jobs in under 15 minutes each in v5.6.5.
# Pool by executable even for long sweeps. Dedicated jobs stay independent.
FAST_SAMPLES = {
    "code_fetch_latency", "cu_grid", "cu_loop", "cu_vmem",
    "grouped_memory_access", "instruction_cost", "instruction_page_chase",
    "instruction_pointer_chase", "instruction_startup", "loop_wait",
    "sustained_memory", "wide_memory",
}
# First scaling value to receive a fresh job budget after the smaller cases
# consumed most of the series budget in the v5.6.5 and v5.6.6 release runs.
LARGE_CASE_START = {
    "altis_raytracing": 512,
    "mixbench": 192,
    "parboil_sgemm": 1536,
    "polybench_bicg": 32768,
    "rodinia_hotspot": 512,
    "rodinia_pathfinder": 500000,
}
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
BASELINE_VERSION = "wave-clock"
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
    "wave-clock": ("mi300x-wave-clock.json.gz", "mi300x-empty-streams.json.gz", "mi300x-store-ack.json.gz",
                   "mi300x-instruction-fetch-layout.json.gz"),
    "v1.4": ("mi300x-v1.4.json.gz", "mi300x-dispatch-variants.json.gz"),
    "v1.2-original": ORIGINAL_SOURCES,
    "v1.2": tuple(WARMED_REPLACEMENTS.get(name, name) for name in ORIGINAL_SOURCES)
    + ("mi300x-empty-kernel-sequences.json.gz",
       "mi300x-wide-memory.json.gz", "mi300x-xcd-line-handoff-consumers.json.gz", "mi300x-h2d-overwrite.json.gz",
       "mi300x-sequential-scan.json.gz", "mi300x-sequential-scan-controls.json.gz", "mi300x-empty-kernel-relaunch.json.gz",
       "mi300x-empty-kernel-release-fence.json.gz", "mi300x-memory-level-bandwidth.json.gz",
       "mi300x-instruction-pointer-chase.json.gz", "mi300x-instruction-startup.json.gz",
       "mi300x-l2-index-probe.json.gz", "mi300x-l2-placement.json.gz",
       "mi300x-hipblaslt.json.gz", "mi300x-aiter-rmsnorm.json.gz",
       "mi300x-aiter-rope.json.gz", "mi300x-aiter-silu-and-mul.json.gz",
       "mi300x-aiter-flash-attention.json.gz", "mi300x-aiter-paged-attention.json.gz",
       "mi300x-aiter-per-token-quant.json.gz", "mi300x-aiter-moe-topk.json.gz",
       "mi300x-rocblas.json.gz",
       "mi300x-miopen.json.gz",
       "mi300x-rocfft.json.gz",
       "mi300x-rocsparse.json.gz",
       "mi300x-rocprim.json.gz",
       "mi300x-tier4.json.gz",
       "mi300x-tier5.json.gz",
       "mi300x-strided-page.json.gz",
       "mi300x-atomic-operations.json.gz",
       "mi300x-instruction-sequence.json.gz",
       "mi300x-xcd-block-handoff.json.gz",
       "mi300x-strided-tile.json.gz",
       "mi300x-gfx942-diagnostics.json.gz",
       "mi300x-memory-return.json.gz"),
}


def reference_paths(version):
    return [Path(__file__).parent / name for name in BASELINE_SOURCES[version]]


REFERENCES = reference_paths(BASELINE_VERSION)
# Memory-Level Bandwidth configurations that wave-clock runs simulate: one
# working set in MiB each for L2, MALL and HBM, and two pass counts for the slope
# that the report charts. The reference keeps every measured configuration.
MEMORY_LEVEL_WORKGROUPS = (1, 32, 64, 128, 304)
MEMORY_LEVEL_WORKING_SETS = (8, 128, 320)
MEMORY_LEVEL_PASSES = (1, 4)
# Compatibility label for the historical profiler path only. Clocked series override both names.
HARDWARE_VALUE_NAME = "MI300X v1.4 kernel time (median)"
# Preserve the collection kind in the reference. Only Tier 1 reports as Micro.
REPORT_GROUP_BY_KIND = {"micro": "micro", "full": "full", "library": "full", "dsl": "full"}
GROUPS = {
    "micro": {"name": "Micro benchmarks"},
    "full": {"name": "Full benchmarks", "headline": True},
}
SHARED_FLAGS = [
    "-timing",
    "-calibration-mode",
    "-kernel-only-tracing",
    "-verify",
    "-disable-rtm",
    "-report-kernel-dispatches",
    "-metric-file-name=timing",
]
COMMON = ["-arch=cdna3", "-gpu=mi300x", *SHARED_FLAGS]
MI355X_FLAGS = ["-arch=cdna4", "-gpu=mi355x", *SHARED_FLAGS]
UNSPECIFIED = "(unspecified)"
UNITS = {
    "offset_bytes": "B",
    "shift_bytes": "B",
    "kib_per_wave": "KiB",
    "loop_head_offset": "B",
    "array_bytes": "B",
    "payload_bytes": "B",
    "payload_kib": "KiB",
    "payload_mib": "MiB",
    "working_set_mib": "MiB",
    "instruction_stride_bytes": "B",
    "region_spacing_bytes": "B",
    "group_stride_bytes": "B",
    "buffer_size_mb": "MiB",
    "cacheline_bytes": "B",
    "lane_stride_bytes": "B",
    "row_stride_bytes": "B",
    "grid_spacing": "Å",
    "amb_temp": "°C",
}
# The parameter that each benchmark's report charts promote to their X axis
# by default (the report's `promote`), declared only where the benchmark has it.
# Keys are public names (strided_access, strided_store and vmem_group are the
# legacy collection IDs of the first three).
PROMOTE = {
    "strided_read": "lane_stride_bytes",
    "strided_write": "lane_stride_bytes",
    "grouped_memory_access": "ops_per_group",
    "sustained_memory": "burst",
    "loop_wait_layout": "loop_head_offset",
    "code_fetch_latency": "loops",
}
# Only MI300X micro benchmarks override the shared defaults. None keeps
# the original scaling axis even when PROMOTE lists the benchmark.
MI300X_MICRO_PROMOTE = {
    "loop_wait_layout": None,
    "fp16_throughput": "threads_per_block",
    "fp32_throughput": "threads_per_block",
    "fp64_throughput": "threads_per_block",
    "int32_throughput": "threads_per_block",
    "memory_level_bandwidth": "workgroups",
    "mfma_issue": "num_waves",
    "wide_memory": "num_waves",
    "shared_mem_bandwidth": "block_size",
    "mixbench": "flops_per_byte",
    "instruction_cost": "ops_per_iter",
    "instruction_sequence": "instruction_gap",
    "loop_wait": "layout",
}
MI300X_MICRO_DIVIDE_BY_X = {
    "sequential_memory_scan": "array_bytes",
    "memory_bandwidth": "buffer_size_mb",
    "instruction_pointer_chase": "target_blocks",
}
# Bind the level to the exact promoted axis. A different promotion does
# not inherit the restriction, even for a benchmark with the same name.
MI300X_PROGRAM_PROMOTE = {
    "instruction_cost": "ops_per_iter",
    "instruction_sequence": "instruction_gap",
    "loop_wait": "layout",
    "code_fetch_latency": "loops",
    "grouped_memory_access": "ops_per_group",
    "sustained_memory": "burst",
}


def report_group(series):
    kind = series.get("kind")
    if kind not in REPORT_GROUP_BY_KIND:
        raise ValueError(f"A series of {series['benchmark']} has kind {kind!r}, expected one of {list(REPORT_GROUP_BY_KIND)}")
    return REPORT_GROUP_BY_KIND[kind]


def planned(rows):
    """Yield the series to run, without the unplanned Memory-Level Bandwidth cases."""
    for row in rows:
        if row["benchmark"] == "memory_level_bandwidth":
            params = row["parameters"]
            kept = (params["workgroups"] in MEMORY_LEVEL_WORKGROUPS
                    and params["working_set_mib"] in MEMORY_LEVEL_WORKING_SETS)
            # Historical references have no wave clock and keep their own plans.
            row["cases"] = [c for c in row["cases"]
                            if "wave_clock" not in c or kept and c["x"] in MEMORY_LEVEL_PASSES]
            if not row["cases"]:
                continue
        yield row


def read_reference(paths, *, allow_pilot=False):
    # A series is identified by its position, so the order of the files and of
    # the series within each file must stay stable.
    sources = []
    streams = None
    for path in paths:
        with gzip.open(path, "rt") as file:
            data = json.load(file)
        if data.get("format") == empty_streams.FORMAT:
            if streams is not None:
                raise ValueError("Duplicate Empty Kernel clock reference")
            streams = empty_streams.series(data, allow_pilot=allow_pilot)
            sources.append(streams)
        else:
            sources.append(list(planned(data["series"])))
    # Replace legacy MI300X Empty Kernel in place in the list of sources.
    # Later supplements must not move the fixed-stream series IDs.
    series = [row for source in sources for row in source
              if streams is None or source is streams or row["benchmark"] != "empty_kernel"
              or row.get("device", "mi300x") != "mi300x"]
    kinds = {}
    for row in series:
        row["benchmark"] = canonical_name(row["benchmark"])
        row["sample"] = canonical_name(row["sample"])
        report_group(row)
        bench, kind = row["benchmark"], row["kind"]
        if kinds.setdefault(bench, kind) != kind:
            raise ValueError(f"{bench} mixes kinds")
    return {"series": series}


def pool_reference(key):
    # Both hosted and lab workers derive their inputs from the same persisted key.
    if not key.startswith("mgpusim-mi355x-"):
        return read_reference(REFERENCES)
    ref = read_reference([Path(__file__).parent.parent / "mi355x" / "reference.json.gz"])
    for row in ref["series"]:
        row["device"] = "mi355x"
    return ref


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
    groups, small, fast = [], {}, {}
    for row in matrix_rows(reference, benchmark):
        series = reference["series"][row["id"]]
        if series.get("dedicated_job"):
            groups.append([row])
        elif row["sample"] in FAST_SAMPLES:
            fast.setdefault(row["sample"], []).append(row)
        elif len(series["cases"]) <= SMALL_SERIES_CASES:
            small.setdefault(row["sample"], []).append(row)
        else:
            groups.append([row])
    for rows in fast.values():
        # Jobs with many cases per series need more headroom.
        limit = 16 if any(len(reference["series"][r["id"]]["cases"]) > SMALL_SERIES_CASES
                          for r in rows) else MAX_SMALL_SERIES_PER_JOB
        groups.extend(rows[i:i + limit] for i in range(0, len(rows), limit))
    for rows in small.values():
        count = min(len(rows), max(BATCHES_PER_SAMPLE, math.ceil(len(rows) / MAX_SMALL_SERIES_PER_JOB)))
        groups += [rows[i::count] for i in range(count)]
    jobs = []
    for rows in groups:
        first = rows[0]["id"]
        ids = f"series {first}" if len(rows) == 1 else f"{len(rows)} series from {first}"
        job = {
            "name": f"{', '.join(sorted({row['benchmark'] for row in rows}))} ({ids})",
            "sample": rows[0]["sample"],
            "series": " ".join(str(row["id"]) for row in rows),
        }
        series = reference["series"][first]
        cutoff = LARGE_CASE_START.get(series["benchmark"])
        if len(rows) == 1 and cutoff is not None:
            sizes = [case["x"] for case in series["cases"]]
            if sizes and min(sizes) < cutoff <= max(sizes):
                for part in ("small", "large"):
                    jobs.append({**job, "part": part, "name": f"{job['name']} {part}"})
                continue
        jobs.append(job)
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


def simulated_launches(path, *, recover=False):
    if not path.is_file():
        return []
    # A process killed during commit can leave a hot rollback journal.
    # Allow SQLite to recover the last committed prefix in the job's own DB.
    mode = "rw" if recover else "ro"
    with closing(sqlite3.connect(path.resolve().as_uri() + "?mode=" + mode, uri=True)) as db:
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


def interrupted_child(returncode):
    return -returncode in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM, signal.SIGKILL)


def run_case(binary, case, directory, remaining, *, env=None, recover_prefix=True, lost=None,
             prefix=(), lab=False, device="mi300x", raise_on_interrupt=False):
    directory.mkdir()
    clock = case.get("wave_clock")
    with (directory / "stdout.log").open("w+") as log:
        indexed = any(arg.startswith("-stream-index=") for arg in case["args"])
        fixed_stream = isinstance(clock, dict) and set(clock) == {"launches", "images"}
        if indexed != fixed_stream or (clock is not None and device != "mi300x"):
            return {"status": "failed", "reason": "Invalid fixed-stream clock configuration."}
        flags = MI355X_FLAGS if device == "mi355x" else COMMON
        command = [*prefix, str(binary), *flags, *case["args"]]
        if clock is not None:
            try:
                if not indexed:
                    if set(clock) == {"manifest"}:
                        clock, env = wave_reference.prepare(clock, directory, env)
                    elif (set(clock) != {"inline", "images", "launches"}
                          or clock["inline"] not in ("store_ack_latency", "instruction_fetch_layout")):
                        raise ValueError("Unknown wave clock format")
                command.append(empty_streams.prepare(clock, directory))
            except (OSError, EOFError, KeyError, TypeError, ValueError, zlib.error) as exc:
                return {"status": "failed", "reason": f"Invalid wave clock input: {exc}"}
        try:
            with subprocess.Popen(command, cwd=directory, env=env, start_new_session=lab,
                                  stdout=log, stderr=subprocess.STDOUT) as process:
                deadline = time.monotonic() + remaining
                try:
                    while True:
                        if lost is not None and lost.is_set():
                            raise InterruptedError("Lease lost during simulation")
                        left = deadline-time.monotonic()
                        try:
                            process.wait(timeout=min(5, left) if lost is not None else left)
                            break
                        except subprocess.TimeoutExpired:
                            if time.monotonic() >= deadline:
                                raise
                except BaseException:
                    process.kill()
                    raise
        except subprocess.TimeoutExpired:
            result = {
                "status": "timeout",
                "reason": "Series budget expired during this configuration.",
            }
            if clock is None and recover_prefix and "-flush-kernel-dispatches" in case["args"]:
                try:
                    result["launches"] = simulated_launches(directory / "timing.sqlite3", recover=True)
                except sqlite3.Error:
                    result["launches"] = []
            return result
        if (lab or raise_on_interrupt) and interrupted_child(process.returncode):
            raise subprocess.CalledProcessError(process.returncode, command)
        launches = []
        if clock is not None:
            if process.returncode == 0:
                try:
                    return empty_streams.results(clock, directory)
                except (OSError, KeyError, TypeError, ValueError, sqlite3.Error) as exc:
                    return {"status": "verification_failed", "reason": f"Invalid wave clock report: {exc}"}
        else:
            try:
                launches = simulated_launches(directory / "timing.sqlite3")
            except sqlite3.Error:
                pass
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


def run_key(tag, run_id, device="mi300x"):
    key = f"mgpusim-{device}-{tag}" if tag else f"mgpusim-{device}-preview-{run_id}"
    if not RUN_KEY.fullmatch(key):
        raise ValueError(f"Invalid calibration report run key {key!r}")
    return key


def report_header(version, revision, device="mi300x"):
    return {
        "title": f"MGPUSim {version} {device.upper()} calibration",
        "description": f"Simulation commit {revision}. Each point records one dispatch: its "
        f"simulated time and its median {device.upper()} timing. Benchmark charts sum the calls of "
        "each kernel at each scaling value.",
        "live": True,  # Required by the schema; the database derives it from the run state.
        "groups": GROUPS,
    }


def benchmark_definitions(series_list):
    benchmarks = {}
    mi300x_micro = set()
    for series in series_list:
        device = series.get("device", "mi300x")
        bench, axis = series["benchmark"], series["axis"]
        if device == "mi300x" and series.get("kind") == "micro":
            mi300x_micro.add(bench)
        # A case may add parameters of its own to those of its series.
        params = {axis: {"unit": UNITS.get(axis, "")}}
        for row in (series, *series["cases"]):
            fields = row.get("parameters", {})
            if UNSPECIFIED in fields.values():
                raise ValueError(f"{bench}: {UNSPECIFIED} is reserved for absent parameters")
            params.update({key: {"unit": UNITS.get(key, "")} for key in fields})
        definition = benchmarks.setdefault(
            bench,
            {
                "scaling_param": axis,
                "params": params,
                "values": {
                    device: {
                        "name": HARDWARE_VALUE_NAME if device == "mi300x" else "MI355X kernel time (median)",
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
        if device == "mi300x" and series["cases"] and "wave_clock" in series["cases"][0]:
            definition["values"][device]["name"] = "MI300X wave-clock span (median)"
            definition["values"]["mgpusim"]["name"] = "MGPUSim wave-clock span"
    for bench, definition in benchmarks.items():
        promote = PROMOTE.get(bench)
        is_mi300x_micro = bench in mi300x_micro
        if is_mi300x_micro:
            promote = MI300X_MICRO_PROMOTE.get(bench, promote)
        if promote in definition["params"] and promote != definition["scaling_param"]:
            definition["promote"] = promote
            if not is_mi300x_micro:
                continue
            if MI300X_PROGRAM_PROMOTE.get(bench) == promote:
                definition["display_level"] = "program"
            if bench in ("strided_read", "strided_write") and promote == "lane_stride_bytes":
                definition["promote_breaks"] = [256, 32768]
        elif is_mi300x_micro and MI300X_MICRO_DIVIDE_BY_X.get(bench) == definition["scaling_param"]:
            definition["divide_by_x"] = True
            if bench == "instruction_pointer_chase":
                definition["display_level"] = "program"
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


def paired_timings(bench, hardware, simulated, demangled, setup=(), *, prefix=False):
    # Hardware times only the second dispatch. A vector trace containing
    # just the primer is indistinguishable from one containing just the chase.
    paired = [None] * len(hardware)
    # Validate the state-establishing kernels before pairing the measured reads.
    if setup:
        if len(simulated) != len(setup) + len(hardware):
            return paired
        for expected, actual in zip(setup, simulated):
            if not same_dispatch([*expected, None], actual, demangled, benchmark=bench):
                return paired
        simulated = simulated[len(setup):]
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
    if len(simulated) == len(hardware) or prefix and len(simulated) < len(hardware):
        for index, (real, sim) in enumerate(zip(hardware, simulated)):
            if (
                same_dispatch(real, sim, demangled, benchmark=bench)
                and math.isfinite(sim[-1])
                and sim[-1] > 0
            ):
                paired[index] = sim[-1]
            elif prefix:
                # Never resynchronize after a missing or mismatched dispatch.
                break
    return paired


def bounded_reason(reason):
    data = reason.encode()
    if len(data) <= REASON_BYTES:
        return reason
    ellipsis = "…"
    kept = data[:REASON_BYTES - len(ellipsis.encode())].decode(errors="ignore")
    return kept + ellipsis


def report_kernel_name(name):
    # cr.plots.kernel is limited to 200 bytes. Tensile symbols can exceed
    # 900. Keep the full symbol for matching and shorten only the plot key.
    raw = name.encode()
    if len(raw) <= 200:
        return name
    return raw[:134].decode(errors="ignore") + ".." + hashlib.sha256(raw).hexdigest()


def case_points(series, case, result, *, non_scaling=()):
    bench, fixed, state = series["benchmark"], series["parameters"], result["status"]
    group = report_group(series)
    device = series.get("device", "mi300x")
    hardware = case["launches"]
    simulated = result.get("launches", [])
    # Some system demanglers cannot decode gfx942 BF16 template arguments.
    # A pinned symbol table is exhaustive, so an unknown symbol cannot match.
    if "kernel_symbols" in series:
        names = {row[0]: series["kernel_symbols"].get(row[0], "") for row in simulated}
    else:
        names = kernel_names(simulated)
    incremental = "-flush-kernel-dispatches" in case.get("args", ())
    paired = paired_timings(bench, hardware, simulated, names, case.get("setup_launches", ()),
                            prefix=incremental and state == "timeout")
    # A mismatched earlier dispatch can change the cache state of every later
    # launch, even when a later symbol and its geometry still match.
    ordered = ("wave_clock" in case or bench == "dispatch_variants" or
               bench == "empty_kernel" and "launch_sequence" in fixed or
               incremental and state != "timeout")
    if (("wave_clock" in case and (state != "complete" or result.get("timer") != empty_streams.ABI
                                   or not wave_reference.matches(case["wave_clock"], simulated)))
            or ordered and any(value is None for value in paired)):
        paired = [None] * len(hardware)
    # Only report data uses the benchmark-wide union. An absent field
    # (e.g. launch_sequence) must stay absent for dispatch matching above.
    params = dict.fromkeys(non_scaling, UNSPECIFIED)
    params.update(fixed)
    params.update(case.get("parameters", {}))
    points = []
    # Each point is one dispatch: the k-th call of its kernel in this case.
    calls = {}
    for index, real in enumerate(hardware):
        kernel = base_kernel_name(real[0])
        calls[kernel] = calls.get(kernel, 0) + 1
        point = {
            "benchmark": bench,
            "group": group,
            "x": case["x"],
            "non_scaling_params": params,
            "launch": {"kernel": report_kernel_name(kernel), "index": calls[kernel]},
            "values": {device: real[-1], "mgpusim": paired[index]},
        }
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
        if real[-1] is None:
            point.setdefault("statuses", {})[device] = {
                "state": "unsupported", "reason": f"No verified {device.upper()} hardware median."
            }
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
        (status["mgpusim"]["reason"] for point in points
         if "mgpusim" in (status := point.get("statuses", {}))), None
    )
    print(f"{line}: {reason}" if reason else line, flush=True)
    if reason and log.is_file():
        print(log_tail(log), flush=True)


def run_series(series_list, binary, output, key, *, benchmarks, budget=BUDGET_SECONDS, start=None):
    """Run the cases of every series, given by ID, within one budget."""
    import report_db

    start = time.monotonic() if start is None else start
    deadline = start + budget
    write = partial(report_db.put_points, key, deadline=start + WRITE_DEADLINE_SECONDS)
    skipped = []
    for series_id, series in series_list.items():
        definition = benchmarks[series["benchmark"]]
        non_scaling = [key for key in definition["params"] if key != definition["scaling_param"]]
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
            points = case_points(series, case, result, non_scaling=non_scaling)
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
    import report_db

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


def select_series(reference, ids, part="all"):
    selected = {i: reference["series"][i] for i in ids}
    if part == "all":
        return selected
    (i,) = ids
    series = selected[i]
    cutoff = LARGE_CASE_START[series["benchmark"]]
    cases = [case for case in series["cases"] if (case["x"] >= cutoff) == (part == "large")]
    return {i: {**series, "cases": cases}}


def sweep(reference, args):
    import report_db

    start = time.monotonic()
    series_list = select_series(reference, args.series, args.part)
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
    run_series(series_list, args.binary, args.output, args.run_key, benchmarks=benchmarks, start=start)


def finalize(reference, args):
    import report_db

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
        "(default: the active MI300X baseline)",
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
    run.add_argument("--part", choices=("all", "small", "large"), default="all")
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
