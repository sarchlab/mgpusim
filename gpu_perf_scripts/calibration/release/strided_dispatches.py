"""Export the published strided-access dispatches and derive medians or read-count slopes."""
import argparse
import csv
import gzip
import hashlib
import io
import json
import statistics
import sys
import tarfile
from collections import defaultdict
from itertools import product
from pathlib import Path

from build_strided_access_reference import POLICIES, READS, STRIDES, WAVES

CASE_FIELDS = ("num_waves", "lane_stride_bytes", "reads_per_lane", "cache_policy")
SWIZZLES = ("cache_swizzle", "address_swizzle")
TIMINGS = ("repetition", "start_ns", "end_ns", "trace_ns", "event_ms", "host_ms")
REFERENCE = Path(__file__).with_name("mi300x-strided-access.json.gz")


def case_fields(mode):
    return CASE_FIELDS + (SWIZZLES if mode == "buffer" else ())


def export(mode, archive, destination):
    with gzip.open(REFERENCE, "rt") as source:
        provenance = json.load(source)["sources"][mode]
    with archive.open("rb") as source:
        if hashlib.file_digest(source, "sha256").hexdigest() != provenance["raw_archive_sha256"]:
            raise ValueError(f"Archive digest differs from the recorded {mode} source")
    # Keep the original measurement order and decimal precision. Omit profiler
    # process identifiers, environment and device inventory from the export.
    output = io.StringIO(newline="")
    writer = csv.writer(output)
    writer.writerow((*case_fields(mode), *TIMINGS))
    with tarfile.open(archive, "r:gz") as source:
        for line in source.extractfile("results/native.jsonl"):
            sample = json.loads(line, parse_float=str)
            trace = sample["trace"]
            start, end = int(trace["Start_Timestamp"]), int(trace["End_Timestamp"])
            duration = sample["trace_ns"]
            if end - start != duration or duration <= 0:
                raise ValueError(f"Invalid dispatch timestamps for {sample['case']}")
            writer.writerow((*sample["case"], sample["repetition"], start, end, duration,
                             sample["event"]["time_ms"], sample["event"]["host_time_ms"]))
    destination.write_bytes(gzip.compress(output.getvalue().encode(), compresslevel=9, mtime=0))


def read_dispatches(mode, path):
    fields = case_fields(mode)
    repetitions = 7 if mode == "buffer" else 3
    cases = defaultdict(dict)
    with gzip.open(path, "rt", newline="") as stream:
        reader = csv.DictReader(stream)
        if reader.fieldnames != [*fields, *TIMINGS]:
            raise ValueError(f"Unexpected {mode} dispatch columns")
        for row in reader:
            key = (*[int(row[field]) for field in fields[:3]], *[row[field] for field in fields[3:]])
            rep, start, end, duration = (int(row[field]) for field in TIMINGS[:4])
            if rep not in range(repetitions) or rep in cases[key] or end - start != duration or duration <= 0:
                raise ValueError(f"Invalid {mode} dispatch for {key}, repetition {rep}")
            cases[key][rep] = duration
    dimensions = [WAVES, STRIDES, READS, POLICIES]
    if mode == "buffer":
        dimensions.extend([("off", "on"), ("off", "on")])
    if set(cases) != set(product(*dimensions)) or any(len(times) != repetitions for times in cases.values()):
        raise ValueError(f"Incomplete {mode} dispatch grid")
    return cases


def summarize(mode, cases, stream):
    writer = csv.writer(stream)
    writer.writerow((*case_fields(mode), "repetitions", "min_ns", "median_ns", "max_ns"))
    for key, samples in sorted(cases.items()):
        values = samples.values()
        writer.writerow((*key, len(values), min(values), statistics.median(values), max(values)))


def slopes(mode, cases, stream):
    fields = case_fields(mode)
    writer = csv.writer(stream)
    writer.writerow((*fields[:2], *fields[3:], "slope_ns_per_round", "slope_cycles_at_1680_mhz"))
    for waves, stride, count, *settings in sorted(cases):
        if count == READS[0]:
            medians = [statistics.median(cases[waves, stride, n, *settings].values()) for n in READS]
            slope = statistics.linear_regression(READS, medians).slope
            writer.writerow((waves, stride, *settings, slope, slope * 1.68))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    for command in ("export", "medians", "slopes"):
        sub = commands.add_parser(command)
        sub.add_argument("mode", choices=("global", "buffer"))
        sub.add_argument("input", type=Path)
        if command == "export":
            sub.add_argument("output", type=Path)
    args = parser.parse_args()
    if args.command == "export":
        export(args.mode, args.input, args.output)
    else:
        cases = read_dispatches(args.mode, args.input)
        (summarize if args.command == "medians" else slopes)(args.mode, cases, sys.stdout)


if __name__ == "__main__":
    main()
