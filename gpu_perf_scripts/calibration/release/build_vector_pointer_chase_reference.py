"""Build the vector pointer-chase reference from the archived MI300X sweep."""

import argparse
import gzip
import hashlib
import io
import json
import statistics
import tarfile
from collections import defaultdict
from decimal import Decimal
from pathlib import Path


def build(archive):
    samples = defaultdict(dict)
    protocol = {"verification": "terminal_offsets_v1", "primer_launches": 1, "cache_entry": "primed",
                "cacheline_bytes": 64, "measure_laps": 4, "rng_seed": 42, "vector_add_warmup": True}
    with tarfile.open(archive) as capture:
        if capture.extractfile("results/exit-status").read().strip() != b"0":
            raise ValueError("Incomplete hardware sweep")
        revision = capture.extractfile("metadata/commit.txt").read().decode().strip()
        rocm = capture.extractfile("metadata/rocm.txt").read().decode().strip()
        src = capture.extractfile("src.tar.gz").read()
        with tarfile.open(fileobj=io.BytesIO(src)) as source:
            manifest = json.load(source.extractfile("tier1/cache_latency_vector/hip/params.json"))
        sizes = manifest["scaling_param"]["values"]
        for line in capture.extractfile("results/runs.jsonl"):
            row = json.loads(line, parse_float=Decimal)
            kernel = row["kernel"]
            params = kernel["params"]
            size, lanes = params["array_bytes"], params["active_lanes"]
            count = params["num_accesses"]
            measured = samples[lanes, size]
            if (kernel["name"] != "vector_pointer_chase_kernel" or kernel["time_ms"] <= 0
                    or size not in sizes or lanes not in (1, 64) or row["rep"] in measured
                    or any(params[key] != value for key, value in protocol.items())
                    or count <= 0 or params["warmup_accesses"] != min(size, 256 << 20) // 64):
                raise ValueError(f"Invalid hardware sample for {lanes} lanes, {size} bytes")
            measured[row["rep"]] = (count, round(kernel["time_ms"] * 1_000_000))

    series = []
    case_id = 500000
    for lanes in (1, 64):
        cases = []
        for size in sizes:
            measured = samples[lanes, size]
            counts = {count for count, _ in measured.values()}
            if set(measured) != set(range(1, 8)) or len(counts) != 1:
                raise ValueError(f"Inconsistent repetitions for {lanes} lanes, {size} bytes")
            count = counts.pop()
            times = [ns for _, ns in sorted(measured.values())]
            case_id += 1
            cases.append({
                "case": case_id, "x": size, "repetitions": len(times), "measured_ns": times,
                "args": [f"-array-bytes={size}", f"-active-lanes={lanes}", "-cacheline-bytes=64",
                         "-measure-laps=4", "-seed=42", f"-num-accesses={count}"],
                "launches": [["vector_pointer_chase_kernel", lanes, 1, 1, lanes, 1, 1,
                              statistics.median(times)]],
            })
        series.append({
            "benchmark": "cache_latency_vector", "kind": "micro", "sample": "cache_latency_vector",
            "axis": "array_bytes", "parameters": {"active_lanes": lanes, "cacheline_bytes": 64,
                                                  "measure_laps": 4, "rng_seed": 42}, "cases": cases,
        })
    return {"benchmark_revision": revision, "rocm_version": rocm, "core_clock_limit_mhz": 1680,
            "timer": "HIP events around measured dispatch",
            "archive_sha256": hashlib.sha256(archive.read_bytes()).hexdigest(),
            "series": series}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    raw = json.dumps(build(args.archive), separators=(",", ":")).encode()
    args.output.write_bytes(gzip.compress(raw, mtime=0))
