"""Build the MI300X reference from the paired AITER collector's dispatches."""

import argparse
import gzip
from hashlib import sha256
from itertools import product
import json
from pathlib import Path
from statistics import median

from build_reference import write

ROOT = Path(__file__).resolve().parents[3] / "amd/benchmarks/aiter"
# First case ID, scaling parameter, non-scaling axes except the clock warmer.
SAMPLES = {
    "aiter_rmsnorm": (3_010_001, "rows", ("hidden", "dtype", "mode")),
    "aiter_rope": (3_020_001, "rows", ("heads", "dtype")),
    "aiter_silu_and_mul": (3_030_001, "rows", ("width", "dtype")),
    "aiter_flash_attention": (3_040_001, "tokens", ("kv_heads",)),
    "aiter_paged_attention": (3_050_001, "context", ("batch",)),
    "aiter_per_token_quant": (3_060_001, "rows", ("width", "dtype")),
    "aiter_moe_topk": (3_070_001, "rows", ("experts", "dtype")),
}


def directory(sample):
    return ROOT / sample.removeprefix("aiter_")


def configurations(sample):
    params = json.loads((directory(sample) / "params.json").read_text())
    if params["benchmark"] != sample:
        raise ValueError("wrong workload manifest")
    axes = {p["name"]: p["values"] for p in [params["scaling_param"], *params["non_scaling_params"]]}
    _, axis, fixed = SAMPLES[sample]
    if params["scaling_param"]["name"] != axis:
        raise ValueError("wrong scaling axis")
    return product(axes[axis], *(axes[k] for k in fixed))


def kernel_names(sample, catalog):
    names = {}
    for k in catalog["kernels"]:
        key = k["dtype"]
        if sample == "aiter_rmsnorm":
            key = (k["dtype"], k["mode"], k["width"])
        if sample in ("aiter_per_token_quant", "aiter_moe_topk"):
            key = (k["dtype"], k["columns"], k["rows_per_block"])
        names[key] = k["trace"]
    count = {"aiter_rmsnorm": 8, "aiter_rope": 2, "aiter_silu_and_mul": 2,
             "aiter_flash_attention": 1, "aiter_paged_attention": 1,
             "aiter_per_token_quant": 8, "aiter_moe_topk": 4}[sample]
    if (len(catalog["kernels"]) != count or len(names) != count or len(set(names.values())) != count
            or len({k["symbol"] for k in catalog["kernels"]}) != count):
        raise ValueError(f"expected {count} distinct {sample} specializations")
    return names


def signature(sample, key, kernels):
    if sample == "aiter_per_token_quant":
        rows, width, dtype = key
        packed = 4 if width == 1024 and rows >= 256 else 1
        return [kernels[dtype, width, packed], 256 * (rows // packed), 1, 1, 256, 1, 1]
    if sample == "aiter_moe_topk":
        rows, experts, dtype = key
        packed = 1 if rows < 1024 else (8 if experts == 8 else 16)
        return [kernels[dtype, experts, packed], 64 * (rows // packed), 1, 1, 64, 1, 1]
    if sample == "aiter_flash_attention":
        return [kernels["bf16"], 512, 8, 1, 512, 1, 1]
    if sample == "aiter_paged_attention":
        _, batch = key
        return [kernels["bf16"], 256, batch, 1, 256, 1, 1]
    if sample == "aiter_rope":
        rows, _, dtype = key
        return [kernels[dtype], 256 * ((rows + 3) // 4), 1, 1, 256, 1, 1]
    if sample == "aiter_silu_and_mul":
        rows, _, dtype = key
        return [kernels[dtype], 512 * rows, 1, 1, 512, 1, 1]
    rows, hidden, dtype, mode = key
    width = 8 if hidden % 8 == 0 else 1
    kernel = kernels[dtype, mode, width]
    threads = 64
    while threads < (hidden // width + 1) // 2 and threads < 256:
        threads *= 2
    packed = min(rows, (1024 if rows < 256 else 256) // threads)
    grid = threads * ((rows + packed - 1) // packed)
    return [kernel, grid, packed, 1, threads, packed, 1]


def build_series(sample, records, catalog):
    first, axis, axes = SAMPLES[sample]
    samples = {key: {} for key in configurations(sample)}
    symbols = {k["trace"]: k["symbol"] for k in catalog["kernels"]}
    kernels = kernel_names(sample, catalog)
    for rec in records:
        key = (rec[axis], *(rec[k] for k in axes))
        rep = rec["repetition"]
        if key not in samples or rep not in range(1, 8) or rec["launch"] != 1:
            raise ValueError(f"unexpected {sample} dispatch at {key}")
        if rep in samples[key]:
            raise ValueError(f"duplicate repetition at {key}")
        start, end = rec["start_ns"], rec["end_ns"]
        if not (0 <= start < end):
            raise ValueError(f"invalid timestamps at {key}")
        if (len(rec["grid"]) != 3 or len(rec["workgroup"]) != 3
                or [rec["kernel"], *rec["grid"], *rec["workgroup"]] != signature(sample, key, kernels)):
            raise ValueError(f"kernel or geometry mismatch at {key}")
        samples[key][rep] = end-start

    series = {}
    for i, (key, reps) in enumerate(samples.items(), first):
        if len(reps) != 7:
            raise ValueError(f"expected seven repetitions at {key}")
        x, *fixed = key
        params = dict(zip(axes, fixed, strict=True))
        dispatch = signature(sample, key, kernels)
        name = dispatch[0]
        group = series.setdefault(tuple(fixed), dict(
            benchmark=sample, sample=sample, kind="library", axis=axis,
            parameters=params, kernel_symbols={}, cases=[]))
        # A row-count threshold can switch the specialization within a series.
        group["kernel_symbols"][symbols[name]] = name
        args = [f"-{axis}={x}", *(f"-{k}={v}" for k, v in params.items())]
        launches = [[*dispatch, median(reps.values())]]
        group["cases"].append(dict(case=i, x=x, args=args, clock_warmup="vector_add",
                                   repetitions=7, launches=launches))
    return list(series.values())


def build_reference(sample, revision, path):
    raw = path.read_bytes()
    if path.suffix == ".gz":
        raw = gzip.decompress(raw)
    catalog = json.loads((directory(sample) / "kernels.json").read_text())
    if revision != catalog["gpu_benchmarks"]:
        raise ValueError("wrong GPU Benchmarks revision for the pinned AITER object")
    return dict(benchmark_revision=revision, device="AMD Instinct MI300X", requested_core_clock_mhz=1680,
                vector_add_warmup=True, timer="Median of seven counter-free rocprofv3 --kernel-trace dispatches",
                manifest_sha256=sha256((directory(sample) / "params.json").read_bytes()).hexdigest(),
                object_sha256=catalog["sha256"],
                dispatches_sha256=sha256(raw).hexdigest(),
                series=build_series(sample, (json.loads(line) for line in raw.splitlines()), catalog))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sample", choices=SAMPLES, default="aiter_rmsnorm")
    parser.add_argument("--revision", required=True)
    parser.add_argument("--dispatches", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    write(args.output, build_reference(args.sample, args.revision, args.dispatches))


if __name__ == "__main__":
    main()
