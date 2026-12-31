"""Rebuild the MI300X launch-count sweep from the seven traced processes per case."""

import csv
import gzip
from hashlib import sha256
from itertools import product
import json
from pathlib import Path
from statistics import median

from build_reference import write

NAME = "dispatch_variants"
VARIANTS = ("bare", "unused_args", "same_end", "cp_end", "one_read", "arg_only", "stencil2d_kernel")
COUNTS = (1, 16, 256, 4096)
REPETITIONS = 7
GEOMETRY = (64, 64, 1, 16, 16, 1)
DIMENSIONS = ("grid_x", "grid_y", "grid_z", "block_x", "block_y", "block_z")
SOURCE = Path(__file__).with_name("mi300x-dispatch-variants-dispatches.csv.gz")
PROVENANCE = Path(__file__).with_name("mi300x-dispatch-variants-provenance.json")
REFERENCE = Path(__file__).with_name("mi300x-dispatch-variants.json.gz")
OBJECT = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench/dispatchvariants/dispatch_variants.hsaco"


def plan():
    """Reconstruct the count-major hardware plan, including the collection-only warmup setting."""
    return [
        dict(case=index, benchmark=NAME, tier=1, axis="launch_count", x=count,
             parameters=dict(block_side=16, grid_side=4, variant=variant, vector_add_warmup="false"))
        for index, (count, variant) in enumerate(product(COUNTS, VARIANTS), 1)
    ]


def launches(rows, case, variant, count):
    samples = [[] for _ in range(count)]
    for rep in range(1, REPETITIONS + 1):
        previous_end = 0
        for index, timings in enumerate(samples, 1):
            row = next(rows, None)
            if row is None:
                raise ValueError(f"Missing dispatch at {case}/{rep}/{index}")
            key = (int(row["case"]), row["variant"], int(row["launch_count"]),
                   int(row["repetition"]), int(row["launch"]))
            start, end = int(row["start_ns"]), int(row["end_ns"])
            # The trace starts with two copies. Only the target sequence
            # (dispatch IDs 3 through count + 2) enters this file.
            if (key != (case, variant, count, rep, index) or
                    int(row["dispatch_id"]) != index + 2 or
                    (row["agent_id"], row["queue_id"]) != ("Agent 1", "1") or
                    tuple(int(row[d]) for d in DIMENSIONS) != GEOMETRY or
                    start < previous_end or end <= start or end - start != int(row["duration_ns"])):
                raise ValueError(f"Unexpected dispatch at {case}/{rep}/{index}")
            timings.append(end - start)
            previous_end = end
    return [[variant, *GEOMETRY, median(timings)] for timings in samples]


def build(rows):
    rows = iter(rows)
    series = {}
    for item in plan():
        case, count = item["case"], item["x"]
        fixed = item["parameters"].copy()
        del fixed["vector_add_warmup"]
        variant = fixed["variant"]
        group = series.setdefault(variant, dict(benchmark=NAME, sample=NAME, kind="micro",
                                               axis=item["axis"], parameters=fixed, cases=[]))
        args = [f"-variant={variant}", f"-launch-count={count}", "-grid-side=4", "-block-side=16"]
        group["cases"].append(dict(case=2_500_000 + case, x=count, args=args, repetitions=REPETITIONS,
                                   launches=launches(rows, case, variant, count)))
    if next(rows, None) is not None:
        raise ValueError("Extra dispatch after final case")
    return list(series.values())


def reference():
    metadata = json.loads(PROVENANCE.read_bytes())
    encoded = (json.dumps(plan(), separators=(",", ":")) + "\n").encode()
    if (sha256(encoded).hexdigest() != metadata["plan_sha256"] or
            sha256(OBJECT.read_bytes()).hexdigest() != metadata["hsaco"] or
            sha256(SOURCE.read_bytes()).hexdigest() != metadata["dispatches"] or
            metadata["verification"] != "both_buffers_v1" or metadata["vector_add_warmup"] is not False or
            metadata["repetitions"] != REPETITIONS or metadata["clock_target"] != 1680):
        raise ValueError("Capture, plan, or embedded code object does not match MI300X provenance")
    with gzip.open(SOURCE, "rt", newline="") as src:
        return dict(benchmark_revision=metadata["commit"], timer="rocprofv3", device="MI300X VF",
                    core_clock_limit_mhz=metadata["clock_target"], vector_add_warmup=False,
                    provenance=metadata, series=build(csv.DictReader(src)))


if __name__ == "__main__":
    write(REFERENCE, reference())
