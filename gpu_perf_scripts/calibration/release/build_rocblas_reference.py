"""Build an offline Tier 3 reference from GPU Benchmarks collect.py JSONL."""

import argparse
import csv
import gzip
from hashlib import sha256
import json
from pathlib import Path

from library_reference import make_series, match_dispatches
from build_reference import write

SAMPLE = "rocblas"
ROOT = Path(__file__).resolve().parent
MANIFEST = ROOT.parents[2] / "amd/benchmarks/rocblas/cases.tsv"
FIRST_CASE = 3_080_001
FIXED = ("operation", "transpose", "batch_count")


def configurations():
    with MANIFEST.open() as file:
        for row in csv.DictReader(file, delimiter="\t"):
            yield (int(row["size"]), row["operation"], row["transpose"], int(row["batch_count"]))


def build_series(rows):
    return make_series(rows, configurations(), SAMPLE, FIXED, FIRST_CASE)


def validate_selection(series, revision):
    match_dispatches(series, revision, MANIFEST, FIXED)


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
