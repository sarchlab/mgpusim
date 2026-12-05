"""Build MI300X CU-loop, workgroup and grouped-memory release baselines.

The plan is the native cu_issue_plan case list enriched with collection case
IDs. Measurements are the verified, counter-free rocprofv3 kernel-trace rows.
Each input configuration contributes exactly seven unique timing samples.
"""

import argparse
import hashlib
import json
from collections import defaultdict
from pathlib import Path
from statistics import median

from build_reference import write

AXES = {"cu_loop": "rounds", "cu_grid": "workgroups", "cu_vmem": "rounds"}


def fields(case):
    sample = case["benchmark"]
    p = case["params"].copy()
    if p.pop("vector_add_warmup") != "false":
        raise ValueError(f"Unexpected warmup in {case['case']}")
    if sample == "cu_loop":
        groups, threads = 1, 64 * p["waves_per_group"]
        name = f"cu_loop_{p['program']}"
    elif sample == "cu_grid":
        groups, threads = p["workgroups"], 256
        name = f"cu_grid_{p['program']}"
    elif sample == "cu_vmem":
        k, groups = p["shape"].split("_g")
        groups, threads = int(groups), 64
        name = f"cu_vmem_{p['operation']}_{k}"
    else:
        raise ValueError(f"Unexpected benchmark {sample}")
    if case["symbol"] != name:
        raise ValueError(f"Wrong native symbol in {case['case']}")
    args = [f"-{key.replace('_', '-')}={p[key]}" for key in sorted(p)]
    x = p.pop(AXES[sample])
    launch = [name, groups * threads, 1, 1, threads, 1, 1]
    return sample, p, x, launch, args


def build(plan, readings, revision):
    cases = {case["case"]: case for case in plan}
    if not cases or len(cases) != len(plan):
        raise ValueError("Empty plan or repeated case IDs")
    samples = defaultdict(dict)
    for row in readings:
        key = row["case"]
        if key not in cases:
            raise ValueError(f"Unknown measurement: {key}")
        if row["tag"] != "time":
            continue
        launch = fields(cases[key])[3]
        if not row["ok"] or row["kernel_ns"] <= 0 or [row["kernel"], *row["grid"], *row["workgroup"]] != launch:
            raise ValueError(f"Invalid trace for {key}")
        rep = row["rep"]
        if rep in samples[key]:
            raise ValueError(f"Duplicate repetition {rep} for {key}")
        samples[key][rep] = row["kernel_ns"]
    grouped = defaultdict(dict)
    for index, key in enumerate(sorted(cases), start=1100000):
        sample, fixed, x, launch, args = fields(cases[key])
        reps = samples[key]
        if set(reps) != set(range(7)):
            raise ValueError(f"{key} has {len(reps)} of the seven expected repetitions")
        times = [reps[i] for i in range(7)]
        series = grouped[sample, tuple(sorted(fixed.items()))]
        if x in series:
            raise ValueError(f"Duplicate parameters for {key}")
        series[x] = {"case": index, "x": x, "args": args, "repetitions": len(times),
                     "measured_ns": times, "launches": [[*launch, median(times)]]}
    series = [
        {"benchmark": sample, "sample": sample, "kind": "micro", "axis": AXES[sample],
         "parameters": dict(p), "cases": [cases[x] for x in sorted(cases)]}
        for (sample, p), cases in sorted(grouped.items())
    ]
    return {"benchmark_revision": revision,
            "timer": "Median of seven independent, counter-free rocprofv3 kernel traces",
            "series": series}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("plan", type=Path)
    parser.add_argument("readings", type=Path, help="JSON lines from the native collector")
    parser.add_argument("output", type=Path)
    parser.add_argument("--revision", required=True, help="GPU Benchmarks source commit")
    args = parser.parse_args()
    with args.readings.open() as rows:
        result = build(json.loads(args.plan.read_text())["cases"], map(json.loads, rows), args.revision)
    result["sources_sha256"] = {
        path.name: hashlib.sha256(path.read_bytes()).hexdigest() for path in (args.plan, args.readings)
    }
    write(args.output, result)
