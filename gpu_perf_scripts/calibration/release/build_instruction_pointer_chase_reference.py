"""Build a MI300X reference from verified instruction_pointer_chase dispatches.

The CSV contains one target dispatch per configuration and repetition.
Required columns: target_blocks, target_order, passes, rep, Kernel_Name,
Grid_Size_{X,Y,Z}, Workgroup_Size_{X,Y,Z}, Start_Timestamp, End_Timestamp.
Timestamps come from rocprofv3 --kernel-trace and use nanoseconds.
"""

import argparse
import csv
import gzip
import hashlib
import json
from collections import defaultdict
from itertools import product
from pathlib import Path
from statistics import median

BENCHMARK = "instruction_pointer_chase"
TARGET_BLOCKS = (16, 32, 64, 128, 256, 512, 768, 896, 960, 1024, 1088, 1152, 1280, 1536, 2048, 4096)
ORDERS = ("sequential", "shuffled")
PASSES = (1, 2, 4, 8)
GEOMETRY = [64, 1, 1, 64, 1, 1]
SHAPE_COLUMNS = [
    f"{kind}_Size_{axis}" for kind in ("Grid", "Workgroup") for axis in "XYZ"
]


def build(rows, repetitions):
    if repetitions <= 0:
        raise ValueError("repetitions must be positive")
    expected_cells = set(product(ORDERS, PASSES, TARGET_BLOCKS))
    expected_reps = set(range(1, repetitions + 1))
    cells = defaultdict(dict)

    for row in rows:
        cell = (row["target_order"], int(row["passes"]), int(row["target_blocks"]))
        order, passes, blocks = cell
        rep = int(row["rep"])
        symbol = f"{BENCHMARK}_{blocks}_{order}"
        if cell not in expected_cells or rep not in expected_reps:
            raise ValueError(f"unexpected configuration {cell}, repetition {rep}")
        if rep in cells[cell]:
            raise ValueError(f"duplicate dispatch for {cell}, repetition {rep}")
        name = row["Kernel_Name"]
        if name.removeprefix("void ").split("(", 1)[0].strip() != symbol:
            raise ValueError(f"{cell}, repetition {rep}: expected kernel {symbol}, got {name}")
        shape = [int(row[column]) for column in SHAPE_COLUMNS]
        if shape != GEOMETRY:
            raise ValueError(f"{cell}, repetition {rep}: incorrect launch dimensions {shape}")
        duration = int(row["End_Timestamp"]) - int(row["Start_Timestamp"])
        if duration <= 0:
            raise ValueError(f"{cell}, repetition {rep}: non-positive dispatch duration")
        cells[cell][rep] = duration

    groups = defaultdict(list)
    for index, (order, passes, blocks) in enumerate(product(ORDERS, PASSES, TARGET_BLOCKS), 1):
        cell = (order, passes, blocks)
        samples = cells[cell]
        missing = expected_reps - samples.keys()
        if missing:
            raise ValueError(f"incomplete collection: {cell} is missing repetitions {sorted(missing)}")
        durations = [samples[rep] for rep in sorted(samples)]
        groups[order, passes].append(
            {
                "case": index,
                "x": blocks,
                "args": [f"-target-blocks={blocks}", f"-target-order={order}", f"-passes={passes}"],
                "repetitions": repetitions,
                "measured_ns": durations,
                "launches": [[f"{BENCHMARK}_{blocks}_{order}", *GEOMETRY, median(durations)]],
            }
        )

    return [
        {
            "benchmark": BENCHMARK,
            "kind": "micro",
            "sample": BENCHMARK,
            "axis": "target_blocks",
            "parameters": {"target_order": order, "passes": passes},
            "cases": cases,
        }
        for (order, passes), cases in groups.items()
    ]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("timings", type=Path)
    parser.add_argument("output", type=Path)
    for name in ("benchmark-revision", "machine", "provider", "rocm-version", "collected-at"):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--code-object", type=Path, required=True)
    parser.add_argument("--clock-limit-mhz", type=int, required=True)
    parser.add_argument("--repetitions", type=int, default=7)
    args = parser.parse_args()

    source = args.timings.read_bytes()
    series = build(csv.DictReader(source.decode().splitlines()), args.repetitions)
    reference = {
        "benchmark_revision": args.benchmark_revision,
        "collection_finished_at": args.collected_at,
        "machine": args.machine,
        "configured_gfx_clock_limit_mhz": args.clock_limit_mhz,
        "provider": args.provider,
        "rocm_version": args.rocm_version,
        "timing_source": "rocprofv3 --kernel-trace dispatch duration",
        "repetitions": args.repetitions,
        "code_object_sha256": hashlib.sha256(args.code_object.read_bytes()).hexdigest(),
        "raw_input": {"name": args.timings.name, "sha256": hashlib.sha256(source).hexdigest()},
        "series": series,
    }
    args.output.write_bytes(
        gzip.compress(json.dumps(reference, separators=(",", ":"), allow_nan=False).encode(), mtime=0)
    )
    print(f"{len(series)} series, {sum(len(group['cases']) for group in series)} cases.")


if __name__ == "__main__":
    main()
