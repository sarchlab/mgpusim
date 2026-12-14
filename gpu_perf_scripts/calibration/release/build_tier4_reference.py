"""Join the ordered MI300X kernel traces to the measured DSL plans."""

import argparse
import gzip
from hashlib import sha256
import json
from pathlib import Path
import re

from build_reference import write
from library_reference import aggregate, measurements

ROOT = Path(__file__).resolve().parents[3]
MANIFEST = ROOT / "amd/benchmarks/tier4/cases.jsonl.gz"
FIRST_CASE = 4_000_001
AXIS = {
    "vector_add": "elements", "reduction": "elements", "dropout": "elements",
    "rmsnorm": "rows", "softmax": "columns",
    "gemm": "m", "fp8_gemm": "m", "pipeline_gemm": "m", "split_k": "k",
    "moe": "tokens", "attention_forward": "sequence_length",
    "attention_backward": "sequence_length", "paged_decode": "kv_length",
}


def configurations():
    with gzip.open(MANIFEST) as f:
        return [json.loads(line) for line in f]


def identity(case):
    return case["op"], case["dsl"], tuple(sorted(case["params"].items()))


def load_plan(case, catalog, revision):
    raw = (catalog / "catalog" / f'{case["id"]}.json').read_bytes()
    plan = json.loads(raw)
    if any(plan.get(k) != v for k, v in case.items()):
        raise ValueError(f'Mismatched catalog entry for case {case["id"]}')
    source = plan["revision"]
    if not re.fullmatch("[0-9a-f]{40}", source) or source != revision:
        raise ValueError(f"Invalid compiler input revision {source}")
    return plan["launches"], sha256(raw).hexdigest(), source


def match_launches(case_id, symbols, launches, timings):
    expected = []
    for launch in launches:
        kernel, trace = launch["kernel"], launch["trace"]
        if not kernel or not trace or symbols.setdefault(kernel, trace) != trace:
            raise ValueError(f"Inconsistent kernel names for case {case_id}")
        expected.append([trace, *launch["grid"], *launch["workgroup"]])
    if expected != [[row[0].split("(", 1)[0], *row[1:-1]] for row in timings]:
        raise ValueError(f"Dispatch differs from the selected DSL plan for case {case_id}")


def build_series(cases, rows, catalog, revision):
    if not cases or [c["id"] for c in cases] != list(range(len(cases))):
        raise ValueError("DSL case IDs must be consecutive")
    if len({(identity(c), c["size"]) for c in cases}) != len(cases):
        raise ValueError("Duplicated DSL case")
    keys = [(c["size"], c["id"]) for c in cases]
    samples = measurements(rows, keys, ("id",))
    groups = {}
    for c, key in zip(cases, keys, strict=True):
        size, idx = key
        op, dsl, _ = identity(c)
        group = groups.setdefault(identity(c), dict(
            benchmark=f"dsl_{op}", sample="tier4", kind="dsl", axis=AXIS[op],
            parameters=dict(dsl=dsl, **c["params"]), dedicated_job=True,
            kernel_symbols={}, cases=[]))
        launches, digest, source = load_plan(c, catalog, revision)
        timings = aggregate(key, samples[key])
        match_launches(idx, group["kernel_symbols"], launches, timings)
        args = [f"-case={idx}", f"-plan-sha256={digest}"]
        group["cases"].append(dict(case=FIRST_CASE + idx, x=size, args=args, revision=source,
                                  clock_warmup="vector_add", repetitions=7, launches=timings))
    return list(groups.values())


def build_reference(catalog, dispatches, revision):
    raw = dispatches.read_bytes()
    if dispatches.suffix == ".gz":
        raw = gzip.decompress(raw)
    series = build_series(configurations(), (json.loads(line) for line in raw.splitlines()), catalog, revision)
    index_bytes = (catalog / "index.json").read_bytes()
    index = json.loads(index_bytes)
    plans = {f'{case["case"] - FIRST_CASE}.json': case["args"][1].removeprefix("-plan-sha256=")
             for row in series for case in row["cases"]}
    if index["revision"] != revision or index["catalog"] != plans:
        raise ValueError("Launch plans differ from the sealed catalog")
    return dict(benchmark_revision=revision, index_sha256=sha256(index_bytes).hexdigest(),
                device="AMD Instinct MI300X", requested_core_clock_mhz=1680,
                vector_add_warmup=True, timer="Median of seven counter-free rocprofv3 --kernel-trace dispatches",
                manifest_sha256=sha256(gzip.decompress(MANIFEST.read_bytes())).hexdigest(), dispatches_sha256=sha256(raw).hexdigest(),
                series=series)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--catalog", type=Path, required=True)
    parser.add_argument("--dispatches", type=Path, required=True)
    parser.add_argument("--revision", required=True, help="GPU Benchmarks kernel compilation commit")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    write(args.output, build_reference(args.catalog, args.dispatches, args.revision))
