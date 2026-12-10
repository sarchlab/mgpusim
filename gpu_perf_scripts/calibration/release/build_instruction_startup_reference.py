"""Build release series from verified MI300X instruction-startup and page-chase CSVs."""

import argparse
import csv
import gzip
import hashlib
import json
from collections import defaultdict
from itertools import product
from pathlib import Path
from statistics import median

from build_instruction_pointer_chase_reference import GEOMETRY, PASSES, SHAPE_COLUMNS

STARTUP = "instruction_startup"
TARGET = f"{STARTUP}_target"
PAGE_CHASE = "instruction_page_chase"
CONDITIONERS = {
    "same_pc": TARGET,
    "same_region": f"{STARTUP}_same_region",
    "different_region": f"{STARTUP}_different_region",
}
REGION_COUNTS = (1, 2, 3, 4, 6, 8, 12, 16, 24, 32, 48, 64)
REGION_SPACINGS = (4096, 65536)


def capture_durations(rows, cases, repetitions, key_for):
    if repetitions <= 0:
        raise ValueError("repetitions must be positive")
    expected_reps = set(range(1, repetitions + 1))
    cells = defaultdict(dict)
    for row in rows:
        key = key_for(row)
        rep = int(row["rep"])
        if key not in cases or rep not in expected_reps:
            raise ValueError(f"unexpected configuration {key}, repetition {rep}")
        if rep in cells[key]:
            raise ValueError(f"duplicate dispatch for {key}, repetition {rep}")
        name = row["Kernel_Name"].removeprefix("void ").split("(", 1)[0].strip()
        if name != cases[key]:
            raise ValueError(f"{key}, repetition {rep}: expected {cases[key]}, got {name}")
        shape = [int(row[column]) for column in SHAPE_COLUMNS]
        if shape != GEOMETRY:
            raise ValueError(f"{key}, repetition {rep}: incorrect launch dimensions {shape}")
        duration = int(row["End_Timestamp"]) - int(row["Start_Timestamp"])
        if duration <= 0:
            raise ValueError(f"{key}, repetition {rep}: non-positive dispatch duration")
        cells[key][rep] = duration

    complete = {}
    for key, symbol in cases.items():
        missing = expected_reps - cells[key].keys()
        if missing:
            raise ValueError(f"incomplete collection: {key} is missing repetitions {sorted(missing)}")
        durations = [cells[key][rep] for rep in sorted(expected_reps)]
        complete[key] = {
            "repetitions": repetitions,
            "measured_ns": durations,
            "launches": [[symbol, *GEOMETRY, median(durations)]],
        }
    return complete


def startup_series(rows, repetitions):
    configs = {conditioner: TARGET for conditioner in CONDITIONERS}
    complete = capture_durations(rows, configs, repetitions, lambda row: row["conditioner"])
    series = []
    for index, (conditioner, symbol) in enumerate(CONDITIONERS.items()):
        case = {
            "case": 1_920_001 + index,
            "x": 1,
            "args": [f"-conditioner={conditioner}"],
            "setup_launches": [[symbol, *GEOMETRY]],
            **complete[conditioner],
        }
        series.append({
            "benchmark": STARTUP,
            "sample": STARTUP,
            "kind": "micro",
            "axis": "num_blocks",
            "parameters": {"conditioner": conditioner},
            "cases": [case],
        })
    return series


def page_key(row):
    return tuple(int(row[name]) for name in ("region_spacing_bytes", "passes", "code_regions"))


def page_chase_series(rows, repetitions):
    configs = {
        (spacing, passes, regions): f"{PAGE_CHASE}_{regions}_{spacing}"
        for spacing, passes, regions in product(REGION_SPACINGS, PASSES, REGION_COUNTS)
    }
    complete = capture_durations(rows, configs, repetitions, page_key)
    groups = defaultdict(list)
    for index, ((spacing, passes, regions), measured) in enumerate(complete.items()):
        groups[spacing, passes].append({
            "case": 1_921_001 + index,
            "x": regions,
            "args": [
                f"-code-regions={regions}",
                f"-region-spacing-bytes={spacing}",
                f"-passes={passes}",
            ],
            **measured,
        })
    return [
        {
            "benchmark": PAGE_CHASE,
            "sample": PAGE_CHASE,
            "kind": "micro",
            "axis": "code_regions",
            "parameters": {"region_spacing_bytes": spacing, "passes": passes},
            "cases": cases,
        }
        for (spacing, passes), cases in groups.items()
    ]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("startup-timings", "page-timings", "startup-code-object", "page-code-object"):
        parser.add_argument(f"--{name}", type=Path, required=True)
    for name in (
        "benchmark-revision", "startup-measurement-revision", "page-measurement-revision",
        "machine", "provider", "rocm-version", "collected-at",
    ):
        parser.add_argument(f"--{name}", required=True)
    parser.add_argument("--clock-limit-mhz", type=int, required=True)
    parser.add_argument("--repetitions", type=int, default=7)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()

    startup_input = args.startup_timings.read_bytes()
    page_input = args.page_timings.read_bytes()
    series = startup_series(csv.DictReader(startup_input.decode().splitlines()), args.repetitions)
    series += page_chase_series(csv.DictReader(page_input.decode().splitlines()), args.repetitions)
    reference = {
        "benchmark_revision": args.benchmark_revision,
        "collection_finished_at": args.collected_at,
        "machine": args.machine,
        "configured_gfx_clock_limit_mhz": args.clock_limit_mhz,
        "provider": args.provider,
        "rocm_version": args.rocm_version,
        "timing_source": "rocprofv3 --kernel-trace dispatch duration",
        "repetitions": args.repetitions,
        "code_objects": {
            STARTUP: hashlib.sha256(args.startup_code_object.read_bytes()).hexdigest(),
            PAGE_CHASE: hashlib.sha256(args.page_code_object.read_bytes()).hexdigest(),
        },
        "raw_inputs": {
            STARTUP: {
                "name": args.startup_timings.name,
                "sha256": hashlib.sha256(startup_input).hexdigest(),
                "collection_revision": args.startup_measurement_revision,
            },
            PAGE_CHASE: {
                "name": args.page_timings.name,
                "sha256": hashlib.sha256(page_input).hexdigest(),
                "collection_revision": args.page_measurement_revision,
            },
        },
        "series": series,
    }
    args.output.write_bytes(
        gzip.compress(json.dumps(reference, separators=(",", ":"), allow_nan=False).encode(), mtime=0)
    )
    print(f"{len(series)} series, {sum(len(group['cases']) for group in series)} cases.")


if __name__ == "__main__":
    main()
