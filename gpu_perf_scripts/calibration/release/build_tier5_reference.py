"""Pair seven verified MI300X traces per inference configuration with the shared launch plans."""

import argparse
import gzip
from hashlib import file_digest, sha256
from itertools import groupby
import json
import math
from pathlib import Path
import re
import tarfile
import tempfile

from build_reference import write
from library_reference import aggregate, measurements

ROOT = Path(__file__).resolve().parents[3]
MANIFEST = ROOT / "amd/benchmarks/tier5/cases.jsonl.gz"
FIRST_CASE = 5_000_001
FIXED = ("precision", "batch", "context")


def configurations(ids=None):
    with gzip.open(MANIFEST) as f:
        cases = [json.loads(line) for line in f]
    if not cases or [c["id"] for c in cases] != list(range(len(cases))):
        raise ValueError("Expected consecutive inference manifest IDs")
    if ids is None:
        return cases
    if not ids or len(set(ids)) != len(ids) or min(ids) < 0 or max(ids) >= len(cases):
        raise ValueError("Invalid or duplicate inference case IDs")
    # The permanent ID refers to the full manifest, including for partial collections.
    return [cases[i] for i in sorted(ids)]


def medians(case, rows):
    """Keep at most one case's raw repetitions in memory."""
    idx = case["id"]

    def checked():
        previous = {}
        for row in rows:
            rep = row["repetition"]
            # The native collector assigns launch numbers in Dispatch_Id
            # order. Adjacent rocprofv3 start timestamps can be inverted.
            if row["launch"] != previous.get(rep, 0) + 1 or row["warmer_gap_ns"] < 0:
                raise ValueError(f"Invalid warmup or dispatch order at case {idx}, repetition {rep}")
            previous[rep] = row["launch"]
            yield dict(row, size=case["model_size"])

    key = (case["model_size"], idx)
    samples = measurements(checked(), [key], ("id",))
    return aggregate(key, samples[key])


def expected_digest(bundle, case):
    raw = (bundle / "expected" / f'{case["id"]}.json').read_bytes()
    data = json.loads(raw)
    n = case["batch"] * case["generated"]
    if (len(data["tokens"]) != n or len(data["maxima"]) != n
            or not all(type(i) is int and 0 <= i < case["vocab"] for i in data["tokens"])
            or not all(math.isfinite(x) for x in data["maxima"])):
        raise ValueError(f'Invalid hardware output for case {case["id"]}')
    return sha256(raw).hexdigest()


def match_plan(case, symbols, timings, bundle, revision):
    idx = case["id"]
    raw = (bundle / "plans" / f"{idx}.json").read_bytes()
    plan = json.loads(raw)
    if plan["revision"] != revision or any(plan.get(k) != v for k, v in case.items()):
        raise ValueError(f"Wrong plan key or revision for case {idx}")
    launches = plan["launches"]
    if len(launches) != len(timings):
        raise ValueError(f"Unexpected dispatch count for case {idx}")
    for launch, actual in zip(launches, timings):
        symbol, name = launch["kernel"], launch["trace"]
        if not symbol or not name or symbols.setdefault(symbol, name) != name:
            raise ValueError(f"Inconsistent kernel names for case {idx}")
        if [name, *launch["grid"], *launch["workgroup"]] != actual[:-1]:
            raise ValueError(f"Dispatch differs from plan for case {idx}")
    return sha256(raw).hexdigest()


def build_series(cases, collections, bundle):
    selected = {c["id"]: c for c in cases}
    if not selected or len(selected) != len(cases):
        raise ValueError("Empty or duplicate inference cases")
    timings = {}
    for revision, rows in collections:
        if not re.fullmatch("[0-9a-f]{40}", revision):
            raise ValueError("Expected full plan revision")
        for idx, observations in groupby(rows, key=lambda row: row["id"]):
            if type(idx) is not int or idx not in selected or idx in timings:
                raise ValueError(f"Unexpected or repeated case {idx}")
            timings[idx] = revision, medians(selected[idx], observations)
    groups = {}
    seen = set()
    for c in cases:
        idx, name, size = c["id"], c["benchmark"], c["model_size"]
        fixed = {k: c[k] for k in FIXED}
        key = (name, *fixed.values())
        if (key, size) in seen or idx not in timings:
            raise ValueError(f"Duplicate key or missing measurements for case {idx}")
        seen.add((key, size))
        series = groups.setdefault(key, dict(benchmark=name, sample=name, axis="model_size", kind="full",
                                             parameters=fixed, dedicated_job=True, kernel_symbols={}, cases=[]))
        revision, launches = timings[idx]
        digest = match_plan(c, series["kernel_symbols"], launches, bundle, revision)
        args = [f"-model-size={size}", *(f"-{k}={v}" for k, v in fixed.items()),
                f"-plan-sha256={digest}", f"-expected-sha256={expected_digest(bundle, c)}",
                "-flush-kernel-dispatches"]
        series["cases"].append(dict(case=FIRST_CASE + idx, x=size, args=args, generated=c["generated"],
                                    plan_revision=revision, clock_warmup="vector_add", repetitions=7, launches=launches))
    return list(groups.values())


def read_trace(path, digest):
    with (gzip.open if path.suffix == ".gz" else open)(path, "rb") as f:
        for line in f:
            digest.update(line)
            yield json.loads(line)


def build_reference(archive, collections, weights_revision, ids=None):
    if not re.fullmatch("[0-9a-f]{40}", weights_revision):
        raise ValueError("Expected full weights helper revision")
    cases = configurations(ids)
    sources, traces = [], []
    for revision, path in collections:
        digest = sha256()
        sources.append((revision, digest))
        traces.append((revision, read_trace(path, digest)))
    with archive.open("rb") as source:
        archive_sha256 = file_digest(source, "sha256").hexdigest()
    with tempfile.TemporaryDirectory() as tmp, tarfile.open(archive, "r:gz") as tar:
        # Use the very plans and expected values that CI will unpack.
        tar.extractall(tmp, filter="data")
        series = build_series(cases, traces, Path(tmp))
    return dict(weights_revision=weights_revision, archive_sha256=archive_sha256,
                manifest_sha256=sha256(gzip.decompress(MANIFEST.read_bytes())).hexdigest(),
                collections=[dict(plan_revision=revision, dispatches_sha256=digest.hexdigest())
                             for revision, digest in sources],
                device="AMD Instinct MI300X", requested_core_clock_mhz=1680, vector_add_warmup=True,
                timer="Median of seven counter-free rocprofv3 --kernel-trace dispatches", series=series)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True, help="Sealed gfx942 archive used by release CI")
    parser.add_argument("--collection", nargs=2, action="append", required=True, metavar=("PLAN_REVISION", "JSONL"),
                        help="Repeat for disjoint collections grouped by case, optionally gzipped")
    parser.add_argument("--weights-revision", required=True, help="GPU Benchmarks input preparation commit")
    parser.add_argument("--ids", type=int, nargs="+", help="Exact subset collected, default: full manifest")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    collections = [(revision, Path(path)) for revision, path in args.collection]
    write(args.output, build_reference(args.archive, collections, args.weights_revision, args.ids))
