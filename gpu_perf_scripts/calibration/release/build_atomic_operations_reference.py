"""Build atomic_operations release cases from the GPU Benchmarks dispatch collector."""

import argparse
import csv
import json
from hashlib import sha256
from pathlib import Path
from statistics import median

from build_reference import write

ROOT = Path(__file__).resolve().parent
OBJECT = ROOT.parents[2] / "amd/benchmarks/microbench/atomicops/atomic_operations.hsaco"
SAMPLE = "atomic_operations"
AXIS = "ops_per_thread"
SIZES = (8, 64, 512)
DIMS = [f"{kind}_Size_{axis}" for kind in ("Grid", "Workgroup") for axis in "XYZ"]
SYMBOLS = {
    ("atomicAdd", "uint32"): "atomic_add_u32",
    ("atomicAdd", "fp32"): "atomic_add_f32",
    ("atomicMin", "uint32"): "atomic_min_u32",
    ("atomicCAS", "uint32"): "atomic_cas_u32",
}


def configurations():
    layouts = [("shared", 0, 1), ("private", 4, 1), *(("strided", s, 1) for s in (16, 64, 128))]
    for blocks in (1, 512, 4096):
        grouped = [("grouped", 4, d) for d in (2, 8, 64)] if blocks > 1 else []
        for (op, dtype), symbol in SYMBOLS.items():
            for ret in ("false", "true"):
                if op == "atomicCAS" and ret == "false":
                    continue
                for layout, stride, sharing in layouts + grouped:
                    params = dict(num_blocks=blocks, threads_per_block=256, atomic_op=op, datatype=dtype,
                                  return_value=ret, address_pattern=layout, lane_stride_bytes=stride,
                                  sharing_degree=sharing)
                    kernel = symbol + ("_ret" if ret == "true" else "")
                    yield params, [kernel, blocks * 256, 1, 1, 256, 1, 1]


def key(x, params):
    return x, tuple(sorted(params.items()))


def read_measurements(directory, plan):
    """Validate each independent warmed launch before taking any medians."""
    ids = {}
    durations = {}
    for entry in plan:
        if entry["benchmark"] != SAMPLE:
            continue
        params = entry["parameters"].copy()
        if entry["tier"] != 1 or entry["axis"] != AXIS or params.pop("vector_add_warmup", None) != "true":
            raise ValueError(f"unexpected atomic plan entry: {entry}")
        k = key(entry["x"], params)
        if k in durations or entry["case"] in ids:
            raise ValueError(f"duplicate atomic plan entry: {entry}")
        ids[entry["case"]] = k
        durations[k] = {}
    signatures = {key(x, params): sig for params, sig in configurations() for x in SIZES}
    if durations.keys() != signatures.keys():
        raise ValueError("the hardware plan must contain the exact 441 atomic_operations cases")
    with (directory / "runs.jsonl").open() as stream:
        for line in stream:
            run = json.loads(line)
            if run["case"] not in ids:
                continue
            k, rep = ids[run["case"]], run["rep"]
            if run["status"] != "ok" or rep not in range(1, 8) or rep in durations[k]:
                raise ValueError(f"invalid or duplicate atomic repetition {k}, {rep}")
            durations[k][rep] = dispatch_time(directory / run["trace_dir"], run["traces"], signatures[k])
    return durations


def dispatch_time(folder, paths, signature):
    targets = []
    warmers = []
    for path in paths:
        with (folder / path).open(newline="") as stream:
            for row in csv.DictReader(stream):
                name = row["Kernel_Name"].partition("(")[0]
                if name == "bench_warmer_kernel":
                    if int(row["End_Timestamp"]) > int(row["Start_Timestamp"]):
                        warmers.append((path, row["Agent_Id"], int(row["End_Timestamp"])))
                elif name.startswith("atomic_"):
                    if [name, *(int(row[k]) for k in DIMS)] != signature:
                        raise ValueError(f"wrong atomic dispatch in {folder}")
                    targets.append((path, row["Agent_Id"], int(row["Start_Timestamp"]), int(row["End_Timestamp"])))
    if len(targets) != 1:
        raise ValueError(f"expected one atomic dispatch in {folder}")
    path, agent, start, end = targets[0]
    if end <= start or not any(f == path and a == agent and t <= start for f, a, t in warmers):
        raise ValueError(f"invalid atomic duration or missing vector-add warmup in {folder}")
    return end - start


def build(durations=None):
    """No measurements yields a planning template only. Never fill missing results."""
    output = []
    for index, (params, signature) in enumerate(configurations()):
        cases = []
        fixed = [f"-{name.replace('_','-')}={value}" for name, value in params.items()]
        for j, x in enumerate(SIZES):
            times = []
            if durations is not None:
                reps = durations[key(x, params)]
                if set(reps) != set(range(1, 8)):
                    raise ValueError(f"incomplete atomic measurements for {params}, {x}")
                times = [reps[i] for i in range(1, 8)]
            cases.append(dict(case=2_200_001 + index * len(SIZES) + j, x=x,
                              args=[f"-ops-per-thread={x}", *fixed], repetitions=len(times), measured_ns=times,
                              launches=[[*signature, median(times) if times else None]]))
        output.append(dict(benchmark=SAMPLE, sample=SAMPLE, kind="micro", axis=AXIS,
                           parameters=params, dedicated_job=params["num_blocks"] > 1, cases=cases))
    return output


def clock_metadata(log):
    samples = [json.loads(line) for line in log.read_text().splitlines()]
    measured = [row for row in samples if row["event"] in ("applied", "sample", "before_restore")]
    if not measured or measured[0]["event"] != "applied" or measured[-1]["event"] != "before_restore":
        raise ValueError("missing MI300X clock readback")
    for row in measured:
        domains = row["domains"]
        if ("MI300X" not in row["gpu"].upper() or row["requested_mhz"] != 1680
                or set(domains) != {f"GFX_{i}" for i in range(8)}
                or any(d["MIN_CLK"] != 1680 or d["MAX_CLK"] != 1680 for d in domains.values())):
            raise ValueError("expected 1680 MHz limits on all eight MI300X XCDs")
    return dict(gpu=measured[0]["gpu"], configured_gfx_mhz=1680,
                clock_log_sha256=sha256(log.read_bytes()).hexdigest())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("--collection", type=Path, help="directory containing collection.json, plan.json and runs.jsonl")
    args = parser.parse_args()
    if not args.collection:
        write(args.output, {"series": build()})
        return
    directory = args.collection
    info = json.loads((directory / "collection.json").read_text())
    if (info["schema_version"] != 1 or info["cpu_verification"] != "on"
            or info["timer"] != "rocprofv3 --kernel-trace" or info["repetitions"] != 7):
        parser.error("expected seven verified rocprofv3 traces per case")
    clocks = clock_metadata(directory.parent / "clocks.jsonl")
    plan = json.loads((directory / "plan.json").read_text())
    series = build(read_measurements(directory, plan))
    write(args.output, dict(benchmark_revision=info["benchmark_revision"],
                            code_object_sha256=sha256(OBJECT.read_bytes()).hexdigest(),
                            timing_source=info["timer"], vector_add_warmup=True,
                            rocprof_version=info["rocprof_version"], series=series, **clocks))


if __name__ == "__main__":
    main()
