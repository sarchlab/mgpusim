"""Reduce verified empty-kernel relaunch traces to a release reference."""

import argparse
import csv
import gzip
import hashlib
import re
from collections import defaultdict
from pathlib import Path
from statistics import median

from build_reference import write

BENCHMARK = "empty_kernel"
PILOT_CONFIGURATIONS = [(blocks, size, mode)
                        for blocks, size in [(1, 128), (2, 256)]
                        for mode in ["each", "end"]]
BLOCK_SIZES = [32, *range(64, 1025, 64)]
GRID_SIZES = [1, 8, 64, 512, 4096, 32768, 100000, 262144]
CONFIGURATIONS = [(blocks, size, mode) for size in BLOCK_SIZES for mode in ["each", "end"]
                  for blocks in GRID_SIZES]
FENCE_HEADERS = {"none": 0x502, "agent": 0xD02, "system": 0x1502}
FENCE_CONFIGURATIONS = [(1, 128, mode, scope) for mode in ["each", "end"] for scope in FENCE_HEADERS]
LAUNCHES = 3
PILOT_LAUNCHES = 5
REPETITIONS = 7


def configurations(launch_count):
    if launch_count == LAUNCHES:
        return CONFIGURATIONS
    if launch_count == PILOT_LAUNCHES:
        return PILOT_CONFIGURATIONS
    raise ValueError(f"unsupported empty-kernel reference launch count: {launch_count}")


def config_key(row):
    return int(row["num_blocks"]), int(row["block_size"]), row["sync_mode"]


def validate_lineage(rows, launch_count):
    expected = {(config, rep) for config in configurations(launch_count)
                for rep in range(1, REPETITIONS + 1)}
    seen = {}
    for row in rows:
        key = config_key(row), int(row["repetition"])
        measured = int(row["measured_launch_count"])
        source = "native_three" if measured == LAUNCHES else "reused_five"
        if (key not in expected or key in seen or int(row["launch_count"]) != launch_count
                or measured not in {launch_count, PILOT_LAUNCHES}
                or not row["trace_file"] or row["source"] != source
                or not re.fullmatch(r"[a-f0-9]{64}", row["trace_sha256"])):
            raise ValueError(f"invalid or duplicate empty-kernel trace lineage: {key}")
        seen[key] = measured
    if seen.keys() != expected:
        raise ValueError(f"empty-kernel trace lineage missing {len(expected - seen.keys())} repetitions")
    return {
        "direct_repetitions": sum(measured == launch_count for measured in seen.values()),
        "prefix_repetitions": sum(measured != launch_count for measured in seen.values()),
    }


def build(rows, launch_count=PILOT_LAUNCHES, *, fence_sweep=False):
    if fence_sweep and launch_count != LAUNCHES:
        raise ValueError("the release-fence sweep uses three launches")
    configs = FENCE_CONFIGURATIONS if fence_sweep else configurations(launch_count)
    config_set = set(configs)
    groups = defaultdict(dict)
    for row in rows:
        config = config_key(row)
        if fence_sweep:
            config += (row["release_fence"],)
        rep, launch = int(row["repetition"]), int(row["launch"])
        if (config not in config_set or int(row["launch_count"]) != launch_count
                or not 1 <= rep <= REPETITIONS or not 1 <= launch <= launch_count
                or launch in groups[config, rep]):
            raise ValueError(f"invalid or duplicate empty-kernel sample: {config}, {rep}, {launch}")
        groups[config, rep][launch] = row

    series = {}
    for index, config in enumerate(configs):
        blocks, size, mode = config[:3]
        scope = config[3] if fence_sweep else None
        timings = [[] for _ in range(launch_count)]
        for rep in range(1, REPETITIONS + 1):
            samples = groups.get((config, rep), {})
            if len(samples) != launch_count:
                raise ValueError(f"incomplete empty-kernel sample: {config}, repetition {rep}")
            previous_end, previous_id = None, None
            queue = samples[1]["agent_id"], samples[1]["queue_id"]
            for launch in range(1, launch_count + 1):
                row = samples[launch]
                start, end = int(row["start_ns"]), int(row["end_ns"])
                dispatch_id = int(row["dispatch_id"])
                if (start < 0 or not 0 < end - start == int(row["duration_ns"])
                        or (row["agent_id"], row["queue_id"]) != queue
                        or (previous_id is not None and dispatch_id <= previous_id)
                        or (previous_end is None and row["gap_ns"])
                        or (previous_end is not None and int(row["gap_ns"]) != start - previous_end)):
                    raise ValueError(f"inconsistent empty-kernel trace: {config}, {rep}, {launch}")
                if scope is not None and (int(row["header"]) != FENCE_HEADERS[scope]
                                          or int(row["setup"]) != 1 or int(row["queue_index"]) != launch - 1):
                    raise ValueError(f"inconsistent AQL packet: {config}, {rep}, {launch}")
                timings[launch - 1].append(end - start)
                previous_end, previous_id = end, dispatch_id

        geometry = [blocks * size, 1, 1, size, 1, 1]
        launches = [["empty_kernel()", *geometry, median(samples)] for samples in timings]
        args = [f"-num-blocks={blocks}", f"-block-size={size}", f"-launch-count={launch_count}", f"-sync-mode={mode}"]
        parameters = dict(block_size=size, launch_count=launch_count, sync_mode=mode)
        first_case = 1_900_001
        if scope is not None:
            args.append(f"-release-fence={scope}")
            parameters["release_fence"] = scope
            first_case = 1_901_001
        case = dict(case=first_case + index, x=blocks, repetitions=REPETITIONS, args=args, launches=launches)
        row = series.setdefault(
            config[1:],
            dict(benchmark=BENCHMARK, sample=BENCHMARK, kind="micro", axis="num_blocks", parameters=parameters, cases=[]),
        )
        row["cases"].append(case)
    return list(series.values())


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("samples", type=Path, help="verified per-dispatch MI300X CSV (.gz)")
    parser.add_argument("output", type=Path)
    parser.add_argument("--source-revision", required=True)
    parser.add_argument("--executable-sha256", required=True)
    parser.add_argument("--launch-count", type=int, choices=[LAUNCHES, PILOT_LAUNCHES], default=PILOT_LAUNCHES)
    parser.add_argument("--lineage", type=Path, help="per-repetition trace provenance CSV (.gz)")
    parser.add_argument("--fence-sweep", action="store_true", help="build the six explicit AQL release-fence cases")
    args = parser.parse_args()
    if bool(args.lineage) != (args.launch_count == LAUNCHES and not args.fence_sweep):
        parser.error("--lineage is required only for the ordinary three-launch reference")
    with gzip.open(args.samples, "rt") as file:
        series = build(csv.DictReader(file), args.launch_count, fence_sweep=args.fence_sweep)
    reference = {
        "series": series,
        "source_revision": args.source_revision,
        "measured_executable_sha256": args.executable_sha256,
        "raw_input": {"name": args.samples.name, "sha256": hashlib.sha256(args.samples.read_bytes()).hexdigest()},
        "configured_gfx_clock_mhz": 1680,
        "timing_source": "rocprofv3 kernel trace, seven processes per configuration, vector-add warmer once per process",
    }
    if args.lineage:
        with gzip.open(args.lineage, "rt") as file:
            counts = validate_lineage(csv.DictReader(file), args.launch_count)
        reference["lineage"] = {
            "name": args.lineage.name,
            "sha256": hashlib.sha256(args.lineage.read_bytes()).hexdigest(),
            **counts,
        }
    write(args.output, reference)
