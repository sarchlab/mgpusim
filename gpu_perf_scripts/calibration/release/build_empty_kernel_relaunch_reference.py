"""Reduce verified empty-kernel relaunch traces to a release reference."""

import argparse
import csv
import gzip
import hashlib
import json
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
SEQUENCES = ("AAA", "ABA", "BAA")
HIP_FENCE_HEADERS = {"agent": 0x0B02, "system": 0x1502}
SEQUENCE_CONFIGURATIONS = [(*config, sequence, scope) for scope in HIP_FENCE_HEADERS
                           for sequence in SEQUENCES for config in CONFIGURATIONS]
SEQUENCE_KERNELS = {"A": "empty_kernel", "B": "empty_kernel_b"}
LAUNCHES = 3
PILOT_LAUNCHES = 5
REPETITIONS = 7


def configurations(launch_count):
    if launch_count == LAUNCHES:
        return CONFIGURATIONS
    if launch_count == PILOT_LAUNCHES:
        return PILOT_CONFIGURATIONS
    raise ValueError(f"unsupported empty-kernel reference launch count: {launch_count}")


def config_key(row, *, fence_sweep=False, sequence_sweep=False):
    config = int(row["num_blocks"]), int(row["block_size"]), row["sync_mode"]
    if fence_sweep:
        config += (row["release_fence"],)
    if sequence_sweep:
        config += (row["launch_sequence"], row["fence_scope"])
    return config


def sweep_configs(launch_count, *, fence_sweep=False, sequence_sweep=False):
    if (fence_sweep or sequence_sweep) and launch_count != LAUNCHES:
        raise ValueError("the fence and sequence sweeps use three launches")
    if fence_sweep and sequence_sweep:
        raise ValueError("HIP sequences and direct AQL are separate sweeps")
    if fence_sweep:
        return FENCE_CONFIGURATIONS
    if sequence_sweep:
        return SEQUENCE_CONFIGURATIONS
    return configurations(launch_count)


def validate_lineage(rows, launch_count, *, fence_sweep=False, sequence_sweep=False):
    configs = sweep_configs(launch_count, fence_sweep=fence_sweep, sequence_sweep=sequence_sweep)
    allowed_counts = {launch_count} if sequence_sweep else {launch_count, PILOT_LAUNCHES}
    expected = {(config, rep) for config in configs
                for rep in range(1, REPETITIONS + 1)}
    seen = {}
    verified_default = 0
    for row in rows:
        key = config_key(row, fence_sweep=fence_sweep, sequence_sweep=sequence_sweep), int(row["repetition"])
        measured = int(row["measured_launch_count"])
        source = "native_three" if measured == LAUNCHES else "reused_five"
        if sequence_sweep and row["fence_scope"] == "agent" and row["source"] == "verified_default_agent":
            source = "verified_default_agent"
            verified_default += 1
        if (key not in expected or key in seen
                or (not sequence_sweep and int(row["launch_count"]) != launch_count)
                or measured not in allowed_counts
                or not row["trace_file"] or row["source"] != source
                or not re.fullmatch(r"[a-f0-9]{64}", row["trace_sha256"])):
            raise ValueError(f"invalid or duplicate empty-kernel trace lineage: {key}")
        seen[key] = measured
    if seen.keys() != expected:
        raise ValueError(f"empty-kernel trace lineage missing {len(expected - seen.keys())} repetitions")
    counts = {
        "direct_repetitions": sum(measured == launch_count for measured in seen.values()),
        "prefix_repetitions": sum(measured != launch_count for measured in seen.values()),
    }
    if sequence_sweep:
        counts["verified_default_agent_repetitions"] = verified_default
    return counts


def validate_scope_packets(proof, executable_sha256):
    if proof["binary_sha256"] != executable_sha256:
        raise ValueError("HIP scope check used a different host executable")
    expected = {(scope, mode, sequence) for scope in (*HIP_FENCE_HEADERS, "default")
                for mode in ("each", "end") for sequence in SEQUENCES}
    seen = set()
    for row in proof["checks"]:
        scope, mode, sequence = row["scope"], row["sync_mode"], row["launch_sequence"]
        key = scope, mode, sequence
        required_header = HIP_FENCE_HEADERS.get(scope if scope != "default" else "agent")
        if (key not in expected or key in seen or row["headers"] != [required_header] * LAUNCHES
                or not row["log"] or not re.fullmatch(r"[a-f0-9]{64}", row["sha256"])
                or ("trace" in row and (not row["trace"]
                    or not re.fullmatch(r"[a-f0-9]{64}", row.get("trace_sha256", ""))))):
            raise ValueError(f"unexpected HIP scope packet proof: {key}")
        seen.add(key)
    if seen != expected:
        raise ValueError(f"missing HIP scope packet proof: {sorted(expected - seen)}")


def build(rows, launch_count=PILOT_LAUNCHES, *, fence_sweep=False, sequence_sweep=False):
    configs = sweep_configs(launch_count, fence_sweep=fence_sweep, sequence_sweep=sequence_sweep)
    config_set = set(configs)
    groups = defaultdict(dict)
    for row in rows:
        config = config_key(row, fence_sweep=fence_sweep, sequence_sweep=sequence_sweep)
        rep, launch = int(row["repetition"]), int(row["launch"])
        if (config not in config_set or (not sequence_sweep and int(row["launch_count"]) != launch_count)
                or not 1 <= rep <= REPETITIONS or not 1 <= launch <= launch_count
                or launch in groups[config, rep]):
            raise ValueError(f"invalid or duplicate empty-kernel sample: {config}, {rep}, {launch}")
        groups[config, rep][launch] = row

    series = {}
    for index, config in enumerate(configs):
        blocks, size, mode = config[:3]
        scope = config[3] if fence_sweep else None
        sequence = config[3] if sequence_sweep else "A" * launch_count
        hip_scope = config[4] if sequence_sweep else None
        names = [SEQUENCE_KERNELS[letter] for letter in sequence]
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
                if sequence_sweep and row["kernel"] != names[launch - 1]:
                    raise ValueError(f"unexpected kernel for sequence: {config}, {rep}, {launch}")
                if scope is not None and (int(row["header"]) != FENCE_HEADERS[scope]
                                          or int(row["setup"]) != 1 or int(row["queue_index"]) != launch - 1):
                    raise ValueError(f"inconsistent AQL packet: {config}, {rep}, {launch}")
                timings[launch - 1].append(end - start)
                previous_end, previous_id = end, dispatch_id

        geometry = [blocks * size, 1, 1, size, 1, 1]
        launches = [[f"{name}()", *geometry, median(samples)]
                    for name, samples in zip(names, timings, strict=True)]
        args = [f"-num-blocks={blocks}", f"-block-size={size}"]
        parameters = dict(block_size=size)
        if not sequence_sweep:
            args.append(f"-launch-count={launch_count}")
            parameters["launch_count"] = launch_count
        args.append(f"-sync-mode={mode}")
        parameters["sync_mode"] = mode
        first_case = 1_900_001
        if scope is not None:
            args.append(f"-release-fence={scope}")
            parameters["release_fence"] = scope
            first_case = 1_901_001
        if sequence_sweep:
            args.extend((f"-launch-sequence={sequence}", f"-fence-scope={hip_scope}"))
            parameters.update(launch_sequence=sequence, fence_scope=hip_scope)
            first_case = 1_902_001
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
    parser.add_argument("--code-object-sha256", help="extracted gfx942 object from the measured sequence executable")
    parser.add_argument("--launch-count", type=int, choices=[LAUNCHES, PILOT_LAUNCHES], default=PILOT_LAUNCHES)
    parser.add_argument("--lineage", type=Path, help="per-repetition trace provenance CSV (.gz)")
    parser.add_argument("--fence-sweep", action="store_true", help="build the six explicit AQL release-fence cases")
    parser.add_argument("--sequence-sweep", action="store_true", help="build the full three-launch HIP order and scope sweep")
    parser.add_argument("--scope-packet-check", type=Path, help="verified HIP fence packet readbacks (.json.gz)")
    args = parser.parse_args()
    count = LAUNCHES if args.sequence_sweep else args.launch_count
    if bool(args.lineage) != (count == LAUNCHES and not args.fence_sweep):
        parser.error("--lineage is required for three-launch HIP references")
    if bool(args.scope_packet_check) != args.sequence_sweep:
        parser.error("--scope-packet-check is required only for --sequence-sweep")
    if args.sequence_sweep and args.fence_sweep:
        parser.error("HIP sequences and direct AQL are separate sweeps")
    if args.sequence_sweep and not re.fullmatch(r"[a-f0-9]{64}", args.code_object_sha256 or ""):
        parser.error("--sequence-sweep requires the SHA-256 of the extracted gfx942 code object")
    if not args.sequence_sweep and args.code_object_sha256 is not None:
        parser.error("--code-object-sha256 is only used with --sequence-sweep")
    with gzip.open(args.samples, "rt") as file:
        series = build(csv.DictReader(file), count, fence_sweep=args.fence_sweep,
                       sequence_sweep=args.sequence_sweep)
    reference = {
        "series": series,
        "source_revision": args.source_revision,
        "measured_executable_sha256": args.executable_sha256,
        "raw_input": {"name": args.samples.name, "sha256": hashlib.sha256(args.samples.read_bytes()).hexdigest()},
        "configured_gfx_clock_mhz": 1680,
        "timing_source": "rocprofv3 kernel trace, seven processes per configuration, vector-add warmer once per process",
    }
    if args.sequence_sweep:
        with gzip.open(args.scope_packet_check, "rt") as file:
            validate_scope_packets(json.load(file), args.executable_sha256)
        reference["measured_code_object_sha256"] = args.code_object_sha256
        reference["scope_packet_check"] = {
            "name": args.scope_packet_check.name,
            "sha256": hashlib.sha256(args.scope_packet_check.read_bytes()).hexdigest(),
        }
    if args.lineage:
        with gzip.open(args.lineage, "rt") as file:
            counts = validate_lineage(csv.DictReader(file), count,
                                      fence_sweep=args.fence_sweep, sequence_sweep=args.sequence_sweep)
        reference["lineage"] = {
            "name": args.lineage.name,
            "sha256": hashlib.sha256(args.lineage.read_bytes()).hexdigest(),
            **counts,
        }
    write(args.output, reference)
