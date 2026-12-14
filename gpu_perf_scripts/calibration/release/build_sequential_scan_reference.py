"""Construct the sequential-scan release plan and attach complete MI300X trace medians."""

import argparse
import csv
import gzip
import hashlib
from pathlib import Path
from statistics import median

from build_reference import write

SAMPLE = "sequential_memory_scan"
READ, WRITE = "sequential_scan_read", "sequential_scan_write"
GEOMETRY = [1, 1, 1, 1, 1, 1]
ORIGINAL = {"after_h2d": [], "after_read": [READ], "after_read_write": [READ, WRITE]}
CONTROLS = {"after_read_write_b": [READ, WRITE], "after_read_h2d_a": [READ], "after_read_h2d_b": [READ]}
CONDITIONS = ORIGINAL | CONTROLS
SIZES = [k << 10 for k in (4, 8, 16, 32, 48, 64, 128, 256, 512)] + [
    m << 20 for m in (1, 2, 3, 4, 6, 8, 16, 32, 64, 128, 192, 256, 384, 512, 1024, 2048, 4096)]


def build(rows, *, controls=False):
    # The two captures used different host executables. Keep their references
    # separate while assigning case IDs across both in manifest order.
    histories = CONTROLS if controls else ORIGINAL
    samples = {}
    for r in rows:
        condition, n, repetition = r["condition"], int(r["size_bytes"]), int(r["repetition"])
        duration = int(r["duration_ns"])
        key = condition, n, repetition
        if (condition not in histories or n not in SIZES or repetition not in range(1, 8)
                or int(r["num_dwords"]) != n // 128 or duration <= 0 or key in samples):
            raise ValueError(f"invalid or duplicate sequential scan measurement: {key}")
        samples[key] = duration

    series = []
    for i, (condition, prep) in enumerate(histories.items(), start=len(ORIGINAL) if controls else 0):
        cases = []
        for j, n in enumerate(SIZES):
            ns = [samples[condition, n, r] for r in range(1, 8) if (condition, n, r) in samples]
            cases.append(dict(case=1_800_001 + i * len(SIZES) + j, x=n, repetitions=len(ns),
                              args=[f"-array-bytes={n}", f"-condition={condition}"],
                              setup_launches=[[k, *GEOMETRY] for k in prep],
                              launches=[[READ, *GEOMETRY, median(ns) if len(ns) == 7 else None]]))
        # A single-lane 4 GiB scan executes 33,554,432 serialized loads.
        # Large cases receive their own CI budget so later sizes can start.
        small = [case for case in cases if case["x"] <= 1 << 20]
        batches = [small] + [[case] for case in cases[len(small):]]
        for batch in batches:
            series.append(dict(benchmark=SAMPLE, sample=SAMPLE, kind="micro", axis="array_bytes",
                               parameters=dict(condition=condition), dedicated_job=True, cases=batch))
    return series


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("--controls", action="store_true", help="build the second capture of three overwrite controls")
    parser.add_argument("--samples", type=Path, help="verified per-repetition MI300X dispatch CSV (.gz)")
    parser.add_argument("--source-revision", required=True)
    parser.add_argument("--executable-sha256")
    args = parser.parse_args()
    result = {"source_revision": args.source_revision}
    if args.samples:
        if not args.executable_sha256:
            parser.error("measured data requires --executable-sha256")
        with gzip.open(args.samples, "rt") as f:
            result["series"] = build(csv.DictReader(f), controls=args.controls)
        result.update(raw_input={"name": args.samples.name, "sha256": hashlib.sha256(args.samples.read_bytes()).hexdigest()},
                      measured_executable_sha256=args.executable_sha256, configured_gfx_clock_mhz=1680,
                      timing_source="final sequential_scan_read, rocprofv3 kernel trace, seven vector-add-warmed runs")
    else:
        result["series"] = build([], controls=args.controls)
    write(args.output, result)
