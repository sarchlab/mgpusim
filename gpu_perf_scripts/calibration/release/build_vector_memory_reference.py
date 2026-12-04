"""Build the MI300X vector memory reference from the three native median CSVs."""

import argparse
import csv
import hashlib
import math
from collections import defaultdict
from pathlib import Path

from build_reference import write

ROUNDS = (1, 8, 64, 512)


def csv_rows(path):
    with path.open(newline="") as file:
        yield from csv.DictReader(file)


def build(stores, lines, grouped):
    series = defaultdict(dict)

    def add(sample, axis, fixed, x, ns, repetitions, kernel):
        if not math.isfinite(ns) or ns <= 0 or repetitions != 7:
            raise ValueError(f"Invalid measurement for {sample}: {ns}, {repetitions} reps")
        group = series[sample, axis, tuple(fixed.items())]
        if x in group:
            raise ValueError(f"Duplicate measurement for {sample}, {fixed}, {x}")
        args = [f"-{k.replace('_', '-')}={v}" for k, v in {**fixed, axis: x}.items()
                if k != "sweep"]
        threads = 64 * fixed.get("num_waves", 1)
        group[x] = dict(x=x, args=args, repetitions=repetitions,
                        launches=[[kernel, threads, 1, 1, threads, 1, 1, ns]])

    for r in csv_rows(stores):
        fixed = dict(num_waves=int(r["waves"]), lane_stride_bytes=int(r["stride_B"]),
                     cache_policy=r["policy"], wave_layout=r["layout"], sweep="bytes")
        add("strided_store", "writes_per_lane", fixed, int(r["writes_per_lane"]),
            round(float(r["median_kernel_ms"]) * 1e6), int(r["repetitions"]), "strided_store")

    for r in csv_rows(lines):
        sample = r["op"]
        stride = int(r["stride_B"])
        if r["layout"] == "private":
            continue  # The cache-line comparison uses the shared layout.
        if stride != int(r["stride_lines"]) * 128 or r["layout"] != "shared":
            raise ValueError(f"Invalid cache-line sweep: {r}")
        fixed = dict(num_waves=int(r["waves"]), lane_stride_bytes=stride,
                     cache_policy=r["policy"], sweep="cache_lines")
        if sample == "strided_store":
            fixed.update(wave_layout="shared")
            axis = "writes_per_lane"
        elif sample == "strided_access":
            fixed.update(load_mode="global", cache_swizzle="off", address_swizzle="off")
            axis = "reads_per_lane"
        else:
            raise ValueError(f"Unknown sample {sample}")
        for x in ROUNDS:
            add(sample, axis, fixed, x, float(r[f"median_ns_{x}"]), 7, sample)

    for r in csv_rows(grouped):
        fixed = dict(operation=r["operation"], ops_per_group=int(r["ops_per_group"]),
                     instruction_stride_bytes=int(r["instruction_stride_bytes"]),
                     group_stride_bytes=int(r["group_stride_bytes"]))
        kernel = f"vmem_{fixed['operation']}_k{fixed['ops_per_group']}"
        add("vmem_group", "num_groups", fixed, int(r["num_groups"]),
            float(r["median_ns"]), int(r["repetitions"]), kernel)

    result = []
    case_id = 600000
    for (sample, axis, fixed), cases in sorted(series.items()):
        expected = (64, 128, 256, 512) if sample == "vmem_group" else ROUNDS
        if sorted(cases) != list(expected):
            raise ValueError(f"Missing measurements for {sample} {fixed}")
        for x in expected:
            case_id += 1
            cases[x]["case"] = case_id
        result.append(dict(benchmark=sample, sample=sample, kind="micro", axis=axis,
                           parameters=dict(fixed), cases=[cases[x] for x in expected]))
    return {"series": result, "sources_sha256": {
        p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in (stores, lines, grouped)
    }}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("stores", "lines", "grouped", "output"):
        parser.add_argument(name, type=Path)
    args = parser.parse_args()
    write(args.output, build(args.stores, args.lines, args.grouped))
