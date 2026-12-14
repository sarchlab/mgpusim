"""Build an offline Tier 3 reference from GPU Benchmarks collect.py JSONL."""

import argparse
import csv
import gzip
from hashlib import sha256
import json
from pathlib import Path

from library_reference import make_series, match_dispatches
from build_reference import write

SAMPLE = "miopen"
ROOT = Path(__file__).resolve().parent
MANIFEST = ROOT.parents[2] / "amd/benchmarks/miopen/cases.tsv"
FIRST_CASE = 3_090_001
FIXED = ("operation", "kernel_size", "solver")


def configurations():
    with MANIFEST.open() as file:
        for row in csv.DictReader(file, delimiter="\t"):
            yield (int(row["size"]), row["operation"], int(row["kernel_size"]), row["solver"])


def build_series(rows):
    return make_series(check_solutions(rows), configurations(), SAMPLE, FIXED, FIRST_CASE)


def check_solutions(rows):
    # A solver may change numerical behavior despite retaining its entry name.
    with gzip.open(MANIFEST.with_name("solutions.json.gz")) as source:
        catalog = json.load(source)
    fields = ("algorithm", "solution_id", "fallback", "workspace_bytes")

    def key(row):
        return (row["size"], *(row[f] for f in FIXED))

    expected = {key(s): tuple(s[f] for f in fields) for s in catalog["solutions"]}
    for row in rows:
        if tuple(row[f] for f in fields) != expected.get(key(row)):
            raise ValueError(f"MIOpen solution changed at {key(row)}")
        yield row


def validate_selection(series, revision):
    match_dispatches(series, revision, MANIFEST, FIXED)


def build_reference(revision, path, baseline_revision, collector_revision):
    raw = path.read_bytes()
    if path.suffix == ".gz":
        raw = gzip.decompress(raw)
    series = build_series(json.loads(line) for line in raw.splitlines())
    validate_selection(series, revision)
    return dict(benchmark_revision=revision, collector_revision=collector_revision,
                source_revisions={"direct": baseline_revision, "native": baseline_revision, "implicit_gemm": revision},
                device="AMD Instinct MI300X", requested_core_clock_mhz=1680,
                vector_add_warmup=True, timer="Median of seven counter-free rocprofv3 --kernel-trace dispatches",
                manifest_sha256=sha256(MANIFEST.read_bytes()).hexdigest(), dispatches_sha256=sha256(raw).hexdigest(),
                series=series)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--revision", required=True, help="GPU Benchmarks manifest and implicit GEMM commit")
    parser.add_argument("--baseline-revision", required=True, help="Direct and BatchNorm capture commit")
    parser.add_argument("--collector-revision", required=True, help="GPU Benchmarks collector commit")
    parser.add_argument("--dispatches", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    write(args.output, build_reference(args.revision, args.dispatches, args.baseline_revision, args.collector_revision))
