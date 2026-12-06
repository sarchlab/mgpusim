"""Build the wide and sustained memory references from counter-free target dispatches."""

import argparse
import csv
import gzip
from io import StringIO
from hashlib import sha256
from itertools import chain, product
from pathlib import Path
from statistics import median

from build_reference import write


def configurations():
    for op, width, waves in product(("read", "write"), (1, 2, 3, 4, 8), (1, 2, 4, 8, 16)):
        suffix = "2x4" if width == 8 else f"x{width}"
        for stride in sorted({4 * width, 32, 128}):
            params = dict(operation=op, dwords_per_lane=width, num_waves=waves, lane_stride_bytes=stride)
            for count in (1, 8, 64, 512):
                yield ("width", op, width, waves, stride, 1, "", count), (
                    "wide_memory", "rounds", params, f"wide_{op}_{suffix}")

    for op, waves, burst, footprint in product(
        ("read", "write"), (1, 2, 4, 8, 16), (0, 1, 4, 8, 16, 32), ("per_group", "per_wave")
    ):
        params = dict(operation=op, num_waves=waves, burst=burst, footprint=footprint)
        for count in (64, 128, 256, 512):
            yield ("sustained", op, 4, waves, 16, burst, footprint, count), (
                "sustained_memory", "instructions_per_lane", params, f"sustained_{op}_k{burst}")


def build_series(rows):
    plan = dict(configurations())
    observed = {key: {} for key in plan}
    for row in rows:
        key = (row["mode"], row["op"], int(row["width"]), int(row["waves"]), int(row["stride_B"]),
               int(row["burst"]), row["footprint"], int(row["count"]))
        rep, ns = int(row["repeat"]), int(row["ns"])
        if key not in plan or row["symbol"] != plan[key][3]:
            raise ValueError(f"Unexpected target dispatch {key}, {row['symbol']}")
        if not 1 <= rep <= 7 or rep in observed[key]:
            raise ValueError(f"Unexpected or duplicate repetition {rep} at {key}")
        if row.get("warm_end_gap_ns") and int(row["warm_end_gap_ns"]) < 0:
            raise ValueError(f"Warmup overlaps target at {key}, repetition {rep}")
        if ns <= 0 or int(row["end_ns"]) - int(row["start_ns"]) != ns:
            raise ValueError(f"Invalid kernel-trace duration at {key}, repetition {rep}")
        observed[key][rep] = ns

    series = {}
    for case_id, (key, (name, axis, params, symbol)) in enumerate(plan.items(), start=1400000):
        if len(observed[key]) != 7:
            raise ValueError(f"Expected seven real kernel traces at {key}, got {len(observed[key])}")
        samples = [observed[key][rep] for rep in range(1, 8)]
        row = series.setdefault(key[:-1], dict(benchmark=name, sample=name, kind="micro",
                                               axis=axis, parameters=params, cases=[]))
        threads, count = 64 * params["num_waves"], key[-1]
        argv = [f"-{k.replace('_', '-')}={v}" for k, v in {**params, axis: count}.items()]
        row["cases"].append(dict(case=case_id, x=count, args=argv, repetitions=len(samples),
                                 clock_warmup="vector_add", measured_ns=samples,
                                 launches=[[symbol, threads, 1, 1, threads, 1, 1, median(samples)]]))
    return list(series.values())


def source_bytes(path):
    data = path.read_bytes()
    return gzip.decompress(data) if path.suffix == ".gz" else data


def readings(path, archived_reads):
    with StringIO(source_bytes(path).decode("ascii"), newline="") as source:
        for row in csv.DictReader(source):
            if (row["mode"] == "width" and row["op"] == "read") != archived_reads:
                raise ValueError(f"Unexpected collection for {row['symbol']} in {path}")
            yield row


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--wide-reads", type=Path, required=True,
                        help="Verified dispatches from the original wide-load sweep")
    parser.add_argument("--new-traces", type=Path, required=True,
                        help="Verified wide stores and sustained reads/writes")
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--revision", required=True, help="GPU Benchmarks commit for the paired suite")
    args = parser.parse_args()
    series = build_series(chain(readings(args.wide_reads, True), readings(args.new_traces, False)))
    write(args.output, {
        "benchmark_revision": args.revision, "vector_add_warmup": True,
        "timer": "Median of seven counter-free rocprofv3 kernel traces",
        "collections": {
            "wide_reads": {"source": args.wide_reads.name.removesuffix(".gz"),
                           "sha256": sha256(source_bytes(args.wide_reads)).hexdigest(),
                           "host_setup": "The original sweep reused a 2064388-byte input allocation across cases. "
                                         "All five target .text sections match the paired suite byte-for-byte."},
            "wide_writes_and_sustained": {"source": args.new_traces.name.removesuffix(".gz"),
                                         "sha256": sha256(source_bytes(args.new_traces)).hexdigest(),
                                         "host_setup": "The paired suite allocates and initializes buffers per case."},
        },
        "series": series,
    })
