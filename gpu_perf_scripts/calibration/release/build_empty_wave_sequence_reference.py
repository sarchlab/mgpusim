"""Reduce ordered MI300X single-wave dispatches to per-launch medians."""

import argparse
import csv
import gzip
import hashlib
import json
import re
from pathlib import Path
from statistics import median

from build_reference import write

BENCHMARK = "empty_wave_sequence"
MODES = ("each", "end")
REPETITIONS = 7
LAUNCHES = 16_384


def durations(rows, mode, repetition):
    """Consume one complete process in dispatch order, including signed gaps."""
    measured = []
    previous_id, previous_end, queue = 0, None, None
    for launch in range(1, LAUNCHES + 1):
        row = next(rows, None)
        if (row is None or row["sync_mode"] != mode or int(row["repetition"]) != repetition
                or int(row["launch"]) != launch or int(row["launch_count"]) != LAUNCHES
                or int(row["num_blocks"]) != 1 or int(row["block_size"]) != 64):
            raise ValueError(f"missing or unexpected wave dispatch: {mode}, {repetition}, {launch}")
        start, end = int(row["start_ns"]), int(row["end_ns"])
        dispatch = int(row["dispatch_id"])
        identity = row["agent_id"], row["queue_id"]
        if (not all(identity) or (queue is not None and identity != queue)
                or dispatch <= previous_id or start < 0 or not 0 < end - start == int(row["duration_ns"])
                or (previous_end is None and row["gap_ns"] != "")
                or (previous_end is not None and int(row["gap_ns"]) != start - previous_end)):
            raise ValueError(f"inconsistent wave trace: {mode}, {repetition}, {launch}")
        measured.append(end - start)
        previous_id, previous_end, queue = dispatch, end, identity
    return measured


def build(samples, lineage):
    with gzip.open(lineage, "rt") as stream:
        metadata = json.load(stream)
    digest = hashlib.sha256(samples.read_bytes()).hexdigest()
    if digest != metadata["raw_input_sha256"]:
        raise ValueError("dispatch archive differs from the recorded input")
    traces = metadata["trace_sha256"]
    if (not re.fullmatch("[0-9a-f]{40}", metadata["source_revision"])
            or not re.fullmatch("[0-9a-f]{64}", metadata["measured_executable_sha256"])
            or set(traces) != set(MODES) or any(len(runs) != REPETITIONS for runs in traces.values())
            or any(not re.fullmatch("[0-9a-f]{64}", sha) for runs in traces.values() for sha in runs)
            or len({sha for runs in traces.values() for sha in runs}) != REPETITIONS * len(MODES)):
        raise ValueError("inconsistent wave trace lineage")

    series = []
    with gzip.open(samples, "rt") as stream:
        rows = csv.DictReader(stream)
        for index, mode in enumerate(MODES):
            runs = [durations(rows, mode, rep) for rep in range(1, REPETITIONS + 1)]
            launches = [["empty_wave", 64, 1, 1, 64, 1, 1, median(times)]
                        for times in zip(*runs, strict=True)]
            case = dict(case=1_904_001 + index, x=LAUNCHES, repetitions=REPETITIONS,
                        args=["-num-blocks=1", "-block-size=64", f"-launch-count={LAUNCHES}", f"-sync-mode={mode}"],
                        launches=launches)
            series.append(dict(benchmark=BENCHMARK, sample="empty_kernel", kind="micro", axis="launch_count",
                               parameters=dict(num_blocks=1, block_size=64, sync_mode=mode), cases=[case]))
        if next(rows, None) is not None:
            raise ValueError("extra wave dispatch after the final run")
    return {
        "series": series,
        "source_revision": metadata["source_revision"],
        "measured_executable_sha256": metadata["measured_executable_sha256"],
        "raw_input": {"name": samples.name, "sha256": digest},
        "lineage": {"name": lineage.name, "sha256": hashlib.sha256(lineage.read_bytes()).hexdigest()},
        "configured_gfx_clock_mhz": 1680,
        "timing_source": "MI300X VF, ROCm 10.2, rocprofv3 1.4.2 kernel trace, seven warmed processes per mode",
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("samples", type=Path)
    parser.add_argument("lineage", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    write(args.output, build(args.samples, args.lineage))
