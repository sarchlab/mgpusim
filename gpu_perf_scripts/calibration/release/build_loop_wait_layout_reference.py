"""Build the fixed-clock MI300X loop-head layout sweep from verified kernel traces."""

import argparse
from collections import defaultdict
from hashlib import sha256
from itertools import product
import json
from pathlib import Path
import re
from statistics import median

from build_loop_kernel_reference import kernel
from build_reference import write


def plan_cases(plan):
    """Index the native schedule by offset in bytes, workgroup size and loop count."""
    cases = {}
    for case in plan:
        sample, p = case["benchmark"], case["params"]
        layout = p.get("layout", "")
        match = re.fullmatch(r"entry_offset_(0|[1-9][0-9]*)", layout)
        if sample != "loop_wait" or not match:
            raise ValueError(f"Unexpected sample or loop layout: {sample}, {layout}")
        key = int(match[1]), p.get("threads_per_block"), p.get("iterations")
        if p != {"instruction": "v_add_u32", "ops_per_iter": 2, "num_blocks": 1,
                 "threads_per_block": key[1], "iterations": key[2],
                 "vector_add_warmup": "false", "layout": layout}:
            raise ValueError(f"Unexpected native kernel parameters for {key}")
        if case["symbol"] != kernel(sample, p) or key in cases:
            raise ValueError(f"Unexpected symbol or repeated native case {key}")
        cases[key] = case
    expected = set(product(range(0, 257, 4), (64, 1024), (64, 128, 256, 512)))
    if cases.keys() != expected:
        raise ValueError("Incomplete or unexpected loop-layout schedule")
    return cases


def build_series(plan, readings):
    cases = plan_cases(plan)
    repetitions = defaultdict(dict)
    for row in readings:
        key = row["offset"], row["threads"], row["iterations"]
        if key not in cases:
            raise ValueError(f"Unknown measurement {key}")
        case = cases[key]
        rep = row["rep"]
        if (row["sample"] != case["benchmark"] or row["symbol"] != case["symbol"]
                or row["grid"] != row["threads"] or row["workgroup"] != row["threads"]
                or row["end_ns"] - row["start_ns"] != row["ns"] or row["ns"] <= 0
                or rep in repetitions[key]):
            raise ValueError(f"Invalid or duplicate trace for {key}, repetition {rep}")
        repetitions[key][rep] = row["ns"]

    series = {}
    for index, (key, case) in enumerate(sorted(cases.items()), start=1200000):
        offset, threads, iterations = key
        reps = repetitions[key]
        if set(reps) != set(range(7)):
            raise ValueError(f"Missing expected repetitions for {key}: {sorted(reps)}")
        times = [reps[i] for i in range(7)]
        p = case["params"].copy()
        del p["vector_add_warmup"]
        args = [f"-{name.replace('_', '-')}={p[name]}" for name in sorted(p)]
        sample = case["benchmark"]
        group = series.setdefault((offset, threads), {
            "benchmark": "loop_wait_layout", "sample": sample, "kind": "micro", "axis": "iterations",
            "parameters": {"loop_head_offset": offset, "threads_per_block": threads}, "cases": [],
        })
        group["cases"].append({
            "case": index, "x": iterations, "args": args, "repetitions": len(times),
            "measured_ns": times,
            "launches": [[case["symbol"], threads, 1, 1, threads, 1, 1, median(times)]],
        })
    return list(series.values())


def check_clock(path):
    limits = re.findall(r"GFX_([0-7]):\s+CLK:.*?MIN_CLK:\s*(\d+) MHz\s+MAX_CLK:\s*(\d+) MHz",
                        path.read_text(), re.S)
    if sorted(limits) != [(str(i), "1680", "1680") for i in range(8)]:
        raise ValueError(f"Expected 1680 MHz minimum and maximum on all eight XCDs in {path}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("plan", type=Path, help="JSON lines from loop_wait_layout_plan.py")
    parser.add_argument("readings", type=Path, help="JSON lines from seven counter-free kernel trace runs")
    parser.add_argument("output", type=Path)
    parser.add_argument("--revision", required=True, help="GPU Benchmarks source commit")
    parser.add_argument("--clock-before", type=Path, required=True)
    parser.add_argument("--clock-after", type=Path, required=True)
    args = parser.parse_args()
    for clock in (args.clock_before, args.clock_after):
        check_clock(clock)
    with args.plan.open() as plan, args.readings.open() as readings:
        series = build_series(map(json.loads, plan), map(json.loads, readings))
    sources = (args.plan, args.readings, args.clock_before, args.clock_after)
    write(args.output, {
        "benchmark_revision": args.revision, "gfx_clock_min_mhz": 1680, "gfx_clock_max_mhz": 1680,
        "vector_add_warmup": False, "timer": "Median of seven counter-free rocprofv3 kernel traces",
        "series": series, "sources_sha256": {path.name: sha256(path.read_bytes()).hexdigest() for path in sources},
    })
