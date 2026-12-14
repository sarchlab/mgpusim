"""Build the MI300X reference from the paired AITER collector's dispatches."""

import argparse
import gzip
from hashlib import sha256
from itertools import product
import json
from pathlib import Path
from statistics import median

from build_reference import write

SAMPLE = "aiter_rmsnorm"
ROOT = Path(__file__).resolve().parents[3] / "amd/benchmarks/aiter/rmsnorm"
PARAMS = ROOT / "params.json"
CATALOG = ROOT / "kernels.json"
FIXED = ("hidden", "dtype", "mode")
FIRST_CASE = 3_010_001


def configurations():
    params = json.loads(PARAMS.read_text())
    axes = {p["name"]: p["values"] for p in [params["scaling_param"], *params["non_scaling_params"]]}
    return product(axes["rows"], *(axes[k] for k in FIXED))


def signature(key, kernels):
    rows, hidden, dtype, mode = key
    width = 8 if hidden % 8 == 0 else 1
    kernel = kernels[dtype, mode, width]
    threads = 64
    while threads < (hidden // width + 1) // 2 and threads < 256:
        threads *= 2
    packed = min(rows, (1024 if rows < 256 else 256) // threads)
    grid = threads * ((rows + packed - 1) // packed)
    return [kernel, grid, packed, 1, threads, packed, 1]


def build_series(records, catalog):
    samples = {key: {} for key in configurations()}
    symbols = {k["trace"]: k["symbol"] for k in catalog["kernels"]}
    kernels = {(k["dtype"], k["mode"], k["width"]): k["trace"] for k in catalog["kernels"]}
    if len(catalog["kernels"]) != 8 or len(kernels) != 8 or len(symbols) != 8 or len(set(symbols.values())) != 8:
        raise ValueError("expected eight distinct AITER specializations")
    for rec in records:
        key = (rec["rows"], *(rec[k] for k in FIXED))
        rep = rec["repetition"]
        if key not in samples or rep not in range(1, 8) or rec["launch"] != 1:
            raise ValueError(f"unexpected RMSNorm dispatch at {key}")
        if rep in samples[key]:
            raise ValueError(f"duplicate repetition at {key}")
        start, end = rec["start_ns"], rec["end_ns"]
        if not (0 <= start < end):
            raise ValueError(f"invalid timestamps at {key}")
        if (len(rec["grid"]) != 3 or len(rec["workgroup"]) != 3
                or [rec["kernel"], *rec["grid"], *rec["workgroup"]] != signature(key, kernels)):
            raise ValueError(f"kernel or geometry mismatch at {key}")
        samples[key][rep] = end-start

    series = {}
    for i, (key, reps) in enumerate(samples.items(), FIRST_CASE):
        if len(reps) != 7:
            raise ValueError(f"expected seven repetitions at {key}")
        rows, *fixed = key
        params = dict(zip(FIXED, fixed, strict=True))
        dispatch = signature(key, kernels)
        name = dispatch[0]
        group = series.setdefault(tuple(fixed), dict(
            benchmark=SAMPLE, sample=SAMPLE, kind="library", axis="rows",
            parameters=params, kernel_symbols={symbols[name]: name}, cases=[]))
        args = [f"-rows={rows}", *(f"-{k}={v}" for k, v in params.items())]
        launches = [[*dispatch, median(reps.values())]]
        group["cases"].append(dict(case=i, x=rows, args=args, clock_warmup="vector_add",
                                   repetitions=7, launches=launches))
    return list(series.values())


def build_reference(revision, path):
    raw = path.read_bytes()
    if path.suffix == ".gz":
        raw = gzip.decompress(raw)
    catalog = json.loads(CATALOG.read_text())
    if revision != catalog["gpu_benchmarks"]:
        raise ValueError("wrong GPU Benchmarks revision for the pinned AITER object")
    return dict(benchmark_revision=revision, device="AMD Instinct MI300X", requested_core_clock_mhz=1680,
                vector_add_warmup=True, timer="Median of seven counter-free rocprofv3 --kernel-trace dispatches",
                manifest_sha256=sha256(PARAMS.read_bytes()).hexdigest(), object_sha256=catalog["sha256"],
                dispatches_sha256=sha256(raw).hexdigest(),
                series=build_series((json.loads(line) for line in raw.splitlines()), catalog))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--dispatches", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    write(args.output, build_reference(args.revision, args.dispatches))
