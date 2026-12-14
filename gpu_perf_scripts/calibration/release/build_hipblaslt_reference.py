"""Build an offline Tier 3 reference from GPU Benchmarks collect.py JSONL."""

import argparse
import csv
import gzip
from hashlib import sha256
import json
from pathlib import Path

from library_reference import make_series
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


def build_series(rows):
    return make_series(rows, configurations(), SAMPLE, FIXED, FIRST_CASE)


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
