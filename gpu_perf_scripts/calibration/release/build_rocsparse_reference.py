"""Build an offline Tier 3 reference from GPU Benchmarks collect.py JSONL."""

import argparse
import csv
import gzip
from hashlib import sha256
import json
from pathlib import Path

from library_reference import aggregate, make_series, match_dispatches, measurements
from build_reference import write

SAMPLE = "rocsparse"
ROOT = Path(__file__).resolve().parent
MANIFEST = ROOT.parents[2] / "amd/benchmarks/rocsparse/cases.tsv"
FIRST_CASE = 3_110_001
FIXED = ("operation", "pattern", "rhs")


def configurations():
    with MANIFEST.open() as file:
        for row in csv.DictReader(file, delimiter="\t"):
            yield (int(row["size"]), row["operation"], row["pattern"], int(row["rhs"]))


def build_series(rows):
    return make_series(rows, configurations(), SAMPLE, FIXED, FIRST_CASE)


def validate_selection(series, revision):
    match_dispatches(series, revision, MANIFEST, FIXED)


def runtime_summary(raw):
    """Keep group-size transfer medians separate from the operator comparisons."""
    keys = (key for key in configurations() if key[1] == "spgemm_numeric")
    samples = measurements((json.loads(line) for line in raw.splitlines()), keys, FIXED)
    result = []
    for key, repetitions in samples.items():
        copies = aggregate(key, repetitions)
        if len(copies) != 1 or copies[0][0] != "__amd_rocclr_copyBuffer":
            raise ValueError(f"Expected one group-size copy per repetition at {key}")
        result.append(dict(size=key[0], pattern=key[2], launch=copies[0]))
    return dict(sha256=sha256(raw).hexdigest(), cases=result)


def build_reference(revision, path, runtime):
    raw = path.read_bytes()
    if path.suffix == ".gz":
        raw = gzip.decompress(raw)
    series = build_series(json.loads(line) for line in raw.splitlines())
    validate_selection(series, revision)
    return dict(benchmark_revision=revision, device="AMD Instinct MI300X", requested_core_clock_mhz=1680,
                vector_add_warmup=True, timer="Median of seven counter-free rocprofv3 --kernel-trace dispatches",
                manifest_sha256=sha256(MANIFEST.read_bytes()).hexdigest(), dispatches_sha256=sha256(raw).hexdigest(),
                series=series, excluded_runtime=runtime_summary(runtime.read_bytes()))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--revision", required=True, help="gpu_benchmarks commit measured")
    parser.add_argument("--dispatches", type=Path, required=True)
    parser.add_argument("--runtime", type=Path, required=True, help="Separate runtime copy JSONL")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    write(args.output, build_reference(args.revision, args.dispatches, args.runtime))
