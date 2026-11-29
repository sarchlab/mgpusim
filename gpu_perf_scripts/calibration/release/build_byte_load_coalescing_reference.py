"""Build the byte-load coalescing reference from the checked-in MI300X medians."""

import argparse
import csv
import hashlib
from decimal import Decimal
from pathlib import Path

from build_reference import write

BENCHMARK = "byte_load_coalescing"
WAVES = (1, 2, 4, 8, 16)
STRIDES = (0, 1, 2, *range(4, 257, 4))
READS = 1024
FIRST_CASE = 300_001
REPETITIONS = {"T": 7, "NT": 5}
HARDWARE = "MI300X VF kernel time (median, supplementary collection)"
# Spread the more expensive wave counts across the 5.5-hour jobs. Stride
# shards share the same report parameters and appear as a single series.
SHARDS = {8: 2, 16: 4}


def median_ns(row, column):
    values = [Decimal(row[f"{column}_{stat}_us"]) * 1000 for stat in ("min", "median", "max")]
    if not all(v.is_finite() and v == v.to_integral_value() for v in values):
        raise ValueError(f"Invalid {column} timing in {row}")
    lower, median, upper = values
    if not 0 < lower <= median <= upper:
        raise ValueError(f"Unordered {column} timing in {row}")
    return int(median)


def build(rows):
    cells = {}
    for row in rows:
        cell = (int(row["waves"]), int(row["stride_bytes"]))
        if cell in cells:
            raise ValueError(f"Repeated wave/stride point {cell}")
        cells[cell] = {policy: median_ns(row, column)
                       for policy, column in (("T", "default"), ("NT", "nt"))}
    if set(cells) != {(waves, stride) for waves in WAVES for stride in STRIDES}:
        raise ValueError("Expected a complete wave/stride grid for both cache policies")

    series = []
    case_id = FIRST_CASE
    for waves in WAVES:
        threads = 64 * waves
        for policy, reps in REPETITIONS.items():
            shard_count = SHARDS.get(waves, 1)
            shards = [[] for _ in range(shard_count)]
            for index, stride in enumerate(STRIDES):
                args = [
                    f"-num-waves={waves}", f"-lane-stride-bytes={stride}",
                    f"-reads-per-lane={READS}", f"-non-temporal={str(policy == 'NT').lower()}",
                ]
                shards[index % shard_count].append({
                    "case": case_id,
                    "x": stride,
                    "args": args,
                    "repetitions": reps,
                    "launches": [[BENCHMARK, threads, 1, 1, threads, 1, 1, cells[waves, stride][policy]]],
                })
                case_id += 1
            series.extend({
                "benchmark": BENCHMARK,
                "sample": BENCHMARK,
                "axis": "lane_stride_bytes",
                "parameters": {"num_waves": waves, "cache_policy": policy, "reads_per_lane": READS},
                "hardware": HARDWARE,
                "cases": shard,
            } for shard in shards)
    return series


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("timings", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    data = args.timings.read_bytes()
    write(args.output, {
        "benchmark_revision": "240422a3e7cf87ee5dcf5dd90c8d1de29d12a8a0",
        "machine": "AMD Instinct MI300X VF",
        "provider": "AMD Developer Cloud",
        "rocm_version": "10.2.0",
        "core_clock_limit_mhz": 1680,
        "timing_source": "rocprofv3 --kernel-trace dispatch duration",
        "collection_date_utc": "2026-11-29",
        "repetitions": REPETITIONS,
        "kernel_sha256": {
            "T": "0577a0d3a9aeb60aa716074e4d5a355f927a11a307c1cf5786cc09e36c433429",
            "NT": "41d2ac164724353fbc40c909fe1852550806fcda467604819c208eada297e770",
        },
        "raw_input": {"name": args.timings.name, "sha256": hashlib.sha256(data).hexdigest()},
        "series": build(csv.DictReader(data.decode().splitlines())),
    })


if __name__ == "__main__":
    main()
