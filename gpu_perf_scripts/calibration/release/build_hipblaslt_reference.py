"""Build an offline Tier 3 reference from GPU Benchmarks collect.py JSONL."""

import argparse
import csv
import gzip
from hashlib import sha256
import json
from pathlib import Path
from statistics import median

from build_reference import write

SAMPLE = "hipblaslt_gemm"
ROOT = Path(__file__).resolve().parent
MANIFEST = ROOT.parents[2] / "amd/benchmarks/hipblaslt/cases.tsv"
FIRST_CASE = 3_000_001
FIXED = ("shape", "dtype", "transpose", "epilogue", "batch_count")


def configurations():
    with MANIFEST.open() as file:
        for row in csv.DictReader(file, delimiter="\t"):
            yield (int(row["size"]), row["shape"], row["dtype"], row["transpose"],
                   row["epilogue"], int(row["batch_count"]))


def measurements(rows):
    samples = {key: {} for key in configurations()}
    for row in rows:
        key = (row["size"], *(row[field] for field in FIXED))
        rep, index = row["repetition"], row["launch"]
        if key not in samples or rep not in range(1, 8) or index < 1:
            raise ValueError(f"Unexpected dispatch at {key}, repetition {rep}, launch {index}")
        launches = samples[key].setdefault(rep, {})
        if index in launches:
            raise ValueError(f"Duplicate launch {index} at {key}, repetition {rep}")
        start, end = row["start_ns"], row["end_ns"]
        if not row["kernel"] or start < 0 or end <= start:
            raise ValueError(f"Invalid kernel or duration at {key}")
        grid, group = row["grid"], row["workgroup"]
        if len(grid) != 3 or len(group) != 3 or min(*grid, *group) <= 0:
            raise ValueError(f"Invalid geometry at {key}")
        launches[index] = ([row["kernel"], *grid, *group], end-start)
    return samples


def aggregate(key, repetitions):
    if len(repetitions) != 7:
        raise ValueError(f"Expected seven repetitions at {key}, got {len(repetitions)}")
    count = len(repetitions[1])
    indices = range(1, count+1)
    if not count or any(launches.keys() != set(indices) for launches in repetitions.values()):
        raise ValueError(f"Inconsistent launch indices at {key}")
    result = []
    for i in indices:
        signature = repetitions[1][i][0]
        if any(launches[i][0] != signature for launches in repetitions.values()):
            raise ValueError(f"Changed kernel or geometry at {key}, launch {i}")
        result.append([*signature, median(launches[i][1] for launches in repetitions.values())])
    return result


def build_series(rows):
    series = {}
    for case, (key, samples) in enumerate(measurements(rows).items(), FIRST_CASE):
        size, *fixed = key
        params = dict(zip(FIXED, fixed, strict=True))
        row = series.setdefault(tuple(fixed), dict(benchmark=SAMPLE, sample=SAMPLE, kind="library",
                                                  axis="size", parameters=params, cases=[]))
        args = [f"-size={size}"] + [f"-{name.replace('_', '-')}={value}" for name, value in params.items()]
        row["cases"].append(dict(case=case, x=size, args=args, clock_warmup="vector_add",
                                 repetitions=7, launches=aggregate(key, samples)))
    return list(series.values())


def validate_selection(series, revision):
    """Reject timing captures that do not describe the exact simulated workload."""
    with gzip.open(MANIFEST.with_name("solutions.json.gz")) as source:
        catalog = json.load(source)
    if catalog["gpu_benchmarks"] != revision:
        raise ValueError("GPU Benchmarks revision differs from the solution catalog")
    expected = {
        (s["size"], *(s[field] for field in FIXED)): [s["kernel"], *s["grid"], *s["workgroup"]]
        for s in catalog["solutions"]
    }
    for row in series:
        fixed = tuple(row["parameters"][field] for field in FIXED)
        for case in row["cases"]:
            key = (case["x"], *fixed)
            signature = expected.pop(key, None)
            if [launch[:-1] for launch in case["launches"]] != [signature]:
                raise ValueError(f"Dispatch differs from the gfx942 solution catalog at {key}")
    if expected:
        raise ValueError("Missing configurations from the gfx942 solution catalog")


def build_reference(revision, path):
    raw = path.read_bytes()
    if path.suffix == ".gz":
        raw = gzip.decompress(raw)
    series = build_series(json.loads(line) for line in raw.splitlines())
    validate_selection(series, revision)
    return dict(benchmark_revision=revision, device="AMD Instinct MI300X", requested_core_clock_mhz=1680,
                vector_add_warmup=True, timer="Median of seven counter-free rocprofv3 --kernel-trace dispatches",
                manifest_sha256=sha256(MANIFEST.read_bytes()).hexdigest(), dispatches_sha256=sha256(raw).hexdigest(),
                series=series)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--revision", required=True, help="gpu_benchmarks commit measured")
    parser.add_argument("--dispatches", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    write(args.output, build_reference(args.revision, args.dispatches))
