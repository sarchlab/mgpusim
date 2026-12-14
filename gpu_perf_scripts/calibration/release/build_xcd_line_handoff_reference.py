"""Build the warmed MI300X handoff reference from verified kernel-trace launch rows."""

import argparse
import csv
import gzip
import hashlib
import itertools
from pathlib import Path
from statistics import median

from build_reference import write

BENCHMARK = "xcd_line_handoff"
PAYLOAD_KIB = (512, 1024, 4096, 16384, 32768, 65536, 131072, 196608,
               229376, 262144, 294912, 327680, 393216)
ROLES = ("producer", "consumer")
CONSUMER_OPS = ("read", "read_write")
REPETITIONS = range(1, 8)


def build(rows):
    """Require a complete collection of ordered pairs on the same queue."""
    measured = {}
    operations = None
    for row in rows:
        # Collections before consumer_op was introduced contain only the original read.
        row_operations = CONSUMER_OPS if "consumer_op" in row else ("read",)
        if operations is not None and operations != row_operations:
            raise ValueError("cannot mix historical rows and rows with consumer_op")
        operations = row_operations
        op = row.get("consumer_op", "read")
        symbol = f"xcd_line_{row['kernel']}"
        if row["kernel"] == "consumer" and op == "read_write":
            symbol = "xcd_line_consumer_rmw"
        if "consumer_op" in row and row.get("kernel_symbol") != symbol:
            raise ValueError(f"unexpected kernel symbol for {op}: {row.get('kernel_symbol')}")
        key = (op, int(row["writers_per_line"]), row["consumer_buffer"],
               int(row["payload_kib"]), int(row["repetition"]), row["kernel"])
        start, end = int(row["start_ns"]), int(row["end_ns"])
        if key in measured or not 0 < start < end:
            raise ValueError(f"duplicate launch or invalid timestamps: {key}")
        measured[key] = (start, end, row["queue_id"], row["raw_dir"])
    if not measured:
        raise ValueError("empty handoff collection")
    expected = set(itertools.product(operations, (1, 2, 4), ("same", "other"), PAYLOAD_KIB, REPETITIONS, ROLES))
    if measured.keys() != expected:
        raise ValueError(f"{len(expected - measured.keys())} missing and {len(measured.keys() - expected)} extra launches")
    series = []
    for op, writers, buffer in itertools.product(operations, (1, 2, 4), ("same", "other")):
        cases = []
        for size in PAYLOAD_KIB:
            timings = {role: [] for role in ROLES}
            for rep in REPETITIONS:
                prod, cons = (measured[op, writers, buffer, size, rep, role] for role in ROLES)
                if prod[1] > cons[0] or prod[2:] != cons[2:]:
                    raise ValueError(f"unpaired dispatches: {writers}, {buffer}, {size}, {rep}")
                for role, dispatch in zip(ROLES, (prod, cons)):
                    timings[role].append(dispatch[1] - dispatch[0])
            consumer = "xcd_line_consumer_rmw" if op == "read_write" else "xcd_line_consumer"
            args = [f"-payload-kib={size}", f"-writers-per-line={writers}", f"-consumer-buffer={buffer}"]
            if operations == CONSUMER_OPS:
                args.append(f"-consumer-op={op}")
            cases.append({
                "case": 1_500_001 + len(series) * len(PAYLOAD_KIB) + len(cases),
                "x": size, "repetitions": len(REPETITIONS),
                "args": args,
                "launches": [[symbol, 32768, 1, 1, 64, 1, 1, median(timings[role])]
                             for symbol, role in zip(("xcd_line_producer", consumer), ROLES)],
            })
        parameters = {"writers_per_line": writers, "consumer_buffer": buffer}
        if operations == CONSUMER_OPS:
            parameters["consumer_op"] = op
        series.append({
            "benchmark": BENCHMARK, "kind": "micro", "sample": BENCHMARK, "axis": "payload_kib",
            "parameters": parameters,
            "cases": cases,
        })
    return series


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("launches", type=Path)
    parser.add_argument("output", type=Path)
    for field in ("benchmark-revision", "object-sha256", "rocm-version", "machine", "collected-at"):
        parser.add_argument(f"--{field}", required=True)
    parser.add_argument("--simulator-object", type=Path, help="Record the embedded file hash when its linker differs")
    args = parser.parse_args()
    data = args.launches.read_bytes()
    content = gzip.decompress(data) if args.launches.suffix == ".gz" else data
    reference = {
        "benchmark_revision": args.benchmark_revision, "object_sha256": args.object_sha256,
        "rocm_version": args.rocm_version, "machine": args.machine,
        "collection_finished_at": args.collected_at,
        "timing_source": "rocprofv3 --kernel-trace, median of seven warmed dispatches",
        "configured_gfx_clock_mhz": 1680, "vector_add_warmup": True,
        "raw_input": {"name": args.launches.name, "sha256": hashlib.sha256(data).hexdigest()},
        "series": build(csv.DictReader(content.decode().splitlines())),
    }
    if args.simulator_object:
        reference["simulator_object_sha256"] = hashlib.sha256(args.simulator_object.read_bytes()).hexdigest()
    write(args.output, reference)


if __name__ == "__main__":
    main()
