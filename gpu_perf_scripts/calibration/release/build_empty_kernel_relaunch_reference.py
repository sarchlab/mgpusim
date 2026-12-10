"""Reduce verified empty-kernel relaunch traces to a release reference."""

import argparse
import csv
import gzip
import hashlib
from collections import defaultdict
from pathlib import Path
from statistics import median

from build_reference import write

BENCHMARK = "empty_kernel"
CONFIGURATIONS = [(blocks, size, mode) for blocks, size in [(1, 128), (2, 256)]
                  for mode in ["each", "end"]]
LAUNCHES = 5
REPETITIONS = 7


def build(rows):
    groups = defaultdict(dict)
    for row in rows:
        config = int(row["num_blocks"]), int(row["block_size"]), row["sync_mode"]
        rep, launch = int(row["repetition"]), int(row["launch"])
        if (config not in CONFIGURATIONS or int(row["launch_count"]) != LAUNCHES
                or not 1 <= rep <= REPETITIONS or not 1 <= launch <= LAUNCHES
                or launch in groups[config, rep]):
            raise ValueError(f"invalid or duplicate empty-kernel sample: {config}, {rep}, {launch}")
        groups[config, rep][launch] = row

    series = []
    for index, config in enumerate(CONFIGURATIONS):
        blocks, size, mode = config
        timings = [[] for _ in range(LAUNCHES)]
        for rep in range(1, REPETITIONS + 1):
            samples = groups.get((config, rep), {})
            if len(samples) != LAUNCHES:
                raise ValueError(f"incomplete empty-kernel sample: {config}, repetition {rep}")
            previous_end, previous_id = None, None
            queue = samples[1]["agent_id"], samples[1]["queue_id"]
            for launch in range(1, LAUNCHES + 1):
                row = samples[launch]
                start, end = int(row["start_ns"]), int(row["end_ns"])
                dispatch_id = int(row["dispatch_id"])
                if (start < 0 or not 0 < end - start == int(row["duration_ns"])
                        or (row["agent_id"], row["queue_id"]) != queue
                        or (previous_id is not None and dispatch_id <= previous_id)
                        or (previous_end is None and row["gap_ns"])
                        or (previous_end is not None and int(row["gap_ns"]) != start - previous_end)):
                    raise ValueError(f"inconsistent empty-kernel trace: {config}, {rep}, {launch}")
                timings[launch - 1].append(end - start)
                previous_end, previous_id = end, dispatch_id

        geometry = [blocks * size, 1, 1, size, 1, 1]
        launches = [["empty_kernel()", *geometry, median(samples)] for samples in timings]
        case = dict(case=1_900_001 + index, x=blocks, repetitions=REPETITIONS,
                    args=[f"-num-blocks={blocks}", f"-block-size={size}",
                          f"-launch-count={LAUNCHES}", f"-sync-mode={mode}"],
                    launches=launches)
        series.append(dict(benchmark=BENCHMARK, sample=BENCHMARK, kind="micro", axis="num_blocks",
                           parameters=dict(block_size=size, launch_count=LAUNCHES, sync_mode=mode),
                           cases=[case]))
    return series


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("samples", type=Path, help="verified per-dispatch MI300X CSV (.gz)")
    parser.add_argument("output", type=Path)
    parser.add_argument("--source-revision", required=True)
    parser.add_argument("--executable-sha256", required=True)
    args = parser.parse_args()
    with gzip.open(args.samples, "rt") as file:
        series = build(csv.DictReader(file))
    write(args.output, {
        "series": series,
        "source_revision": args.source_revision,
        "measured_executable_sha256": args.executable_sha256,
        "raw_input": {"name": args.samples.name, "sha256": hashlib.sha256(args.samples.read_bytes()).hexdigest()},
        "configured_gfx_clock_mhz": 1680,
        "timing_source": "rocprofv3 kernel trace, seven processes per configuration, vector-add warmer once per process",
    })
