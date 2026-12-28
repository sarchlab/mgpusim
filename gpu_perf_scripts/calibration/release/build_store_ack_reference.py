"""Import the unmodified five-process Store Ack Latency collection."""

import argparse
import gzip
import json
from itertools import product
from pathlib import Path
from statistics import median

from build_empty_streams_reference import csv_rows, digest, lines, load, pack_image
from empty_streams import valid_ns

BENCH = "store_ack_latency"
REVISION = "22fab13001abceffec80d3f2c96acdfe7f0c06c6"
SOURCES = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench/storeacklatency"
COPY = "__amd_rocclr_copyBuffer"
BURSTS = (1, 2, 4, 8, 16, 32, 64)


def validate_clock(path):
    rows = list(lines(path))
    stages = [r["event"] for r in rows]
    if (len(rows) < 5 or stages[:2] != ["before", "applied"] or stages[-2:] != ["before_restore", "restored"]
            or set(stages[2:-2]) != {"sample"}):
        raise ValueError("Missing capture clock checks")
    for r in rows:
        if ("MI300X" not in r["gpu"] or r["requested_mhz"] != 1680 or r["pci"] != rows[0]["pci"]
                or set(r["domains"]) != {f"GFX_{i}" for i in range(8)}):
            raise ValueError("Unexpected GPU or clock policy")
        for domain, d in r["domains"].items():
            for limit in ["MIN_CLK", "MAX_CLK"]:
                expected = rows[0]["domains"][domain][limit] if r["event"] in ("before", "restored") else 1680
                if d[limit] != expected:
                    raise ValueError("Unexpected clock bounds")


def read_process(root, run, symbol, params):
    folder = f'dispatch/{BENCH}/{run["case"]}/{run["rep"]}'
    if run["trace_dir"] != folder or run["traces"] != ["clock_kernel_trace.csv"] or run["status"] != "ok":
        raise ValueError(f"Bad process record for {folder}")
    directory = root / folder
    event, = (r for r in lines(directory/"benchmark.jsonl") if r["type"] == "kernel")
    size = params["waves"] * 64
    expected = dict(params, threads_per_block=size, payload_bytes_moved=params["waves"] * 32 * 2**20,
                    verification="full_cpu_v1")
    if event["name"] != symbol or event["iter"] != 0 or event["params"] != expected:
        raise ValueError(f"Incorrect benchmark or verification in {folder}")

    rows = list(csv_rows(directory / "clock_kernel_trace.csv"))
    if len(rows) != 3 or len({(r["Agent_Id"], r["Queue_Id"]) for r in rows}) != 1:
        raise ValueError(f"Expected three dispatches on one queue in {folder}")
    for i, row in enumerate(rows, 1):
        name, width, lds = (symbol, size, 65536) if i == 2 else (COPY, 512, 0)
        shape = [int(row[f"{key}_Size_{d}"]) for key in ("Grid", "Workgroup") for d in "XYZ"]
        if (int(row["Dispatch_Id"]) != i or row["Kernel_Symbol"] != name or row["Kernel_Name"] != name
                or row["GPU_Arch"] != "gfx942" or shape != [width, 1, 1] * 2
                or int(row["Group_Segment_Size"]) != lds or int(row["Private_Segment_Size"]) != 0
                or row["Kernarg_Storage"] != "gpu-coarse" or row["Wave_Log_Storage"] != "gpu-coarse"
                or not valid_ns(int(row["Duration_ns"]))):
            raise ValueError(f"Invalid dispatch {i} in {folder}")
    return rows


def build(root):
    meta = load(root / "collection.json")
    clocks = root.parent / "clocks.jsonl"
    validate_clock(clocks)
    if (meta["benchmark_revision"] != REVISION or meta["cpu_verification"] != "on"
            or meta["timer"] != "wave-clock" or meta["repetitions"] != 5):
        raise ValueError("Expected verified five-process wave-clock capture at the pinned revision")
    plan = load(root / "plan.json")
    runs = list(lines(root / "runs.jsonl"))
    records = {(r["case"], r["rep"]): r for r in runs}
    medians = iter(lines(root / "medians.jsonl"))
    sweep = product(BURSTS, range(1, 8), (0, 2048))
    if len(records) != len(runs) or len(records) != 490:
        raise ValueError("Duplicate or missing runs")
    groups, images, ledger = {}, {}, []
    for i, (case, (k, waves, offset)) in enumerate(zip(plan, sweep, strict=True), 1):
        fixed = dict(waves=waves, offset_bytes=offset, kib_per_wave=512, sweeps=64, workgroups=1)
        if case != dict(case=i, benchmark=BENCH, tier=1, axis="burst", x=k,
                        parameters=dict(fixed, vector_add_warmup="false")):
            raise ValueError(f"Invalid plan at case {i}")
        symbol = f"{BENCH}_k{k}"
        traces = [read_process(root, records[i, rep], symbol, dict(fixed, burst=k)) for rep in range(1, 6)]
        # Keep both runtime copies in the physical record. Only the middle
        # dispatch is the operator. The simulator transfers the same buffers.
        for j, rows in enumerate(zip(*traces, strict=True), 1):
            row = rows[0]
            name, obj, src = row["Kernel_Symbol"], row["Object_SHA256"], row["Source_SHA256"]
            if name not in images:
                if name == symbol and src != digest(SOURCES / (name + ".hsaco")):
                    raise ValueError(f"Measured source differs from embedded {name}")
                images[name] = pack_image(root / "objects", name, obj, src)
            image = images[name]
            if any((r["Source_SHA256"], r["Object_SHA256"]) != (image["source_sha256"], image["sha256"])
                   for r in rows):
                raise ValueError(f"Changed code object for {name}")
            width = int(row["Grid_Size_X"])
            dispatch = dict(kernel_symbol=name, source_sha256=src, object_sha256=obj, grid=[width, 1, 1],
                            workgroup=[width, 1, 1], private_segment_size=0, group_segment_size=int(row["Group_Segment_Size"]),
                            kernarg_storage="gpu-coarse", wave_log_storage="gpu-coarse")
            ns = median(int(r["Duration_ns"]) for r in rows)
            expected = dict(dispatch, kernel=name, gpu_arch="gfx942", queue=0, timer="wave-clock",
                            benchmark=BENCH, case=i, launch=j, repetitions=5, duration_ns=ns)
            if expected != next(medians, None):
                raise ValueError(f"Inconsistent median at case {i}, dispatch {j}")
            ledger.append(expected)
            if j == 2:
                target, measured = dispatch, ns

        series = groups.setdefault((waves, offset), dict(benchmark=BENCH, sample=BENCH, kind="micro", axis="burst",
                                                         parameters=fixed, kernel_symbols={}, cases=[]))
        # Keep one chart across K, matching the actual symbol in the clock identity.
        series["kernel_symbols"][symbol] = BENCH
        args = [f"-burst={k}", *(f"-{key.replace('_', '-')}={val}" for key, val in fixed.items())]
        clock = dict(inline=BENCH, launches=[target], images={symbol: images[symbol]})
        series["cases"].append(dict(case=i, x=k, args=args, repetitions=5, vector_add_warmup=False,
                                    launches=[[BENCH, *target["grid"], *target["workgroup"], measured]],
                                    wave_clock=clock))
    if next(medians, None) is not None:
        raise ValueError("Extra dispatch median")
    hashes = {f: digest(root/f) for f in ("collection.json", "plan.json", "runs.jsonl", "medians.jsonl")}
    hashes["clocks.jsonl"] = digest(clocks)
    return dict(series=list(groups.values()), revision=REVISION, hashes=hashes, physical_dispatches=ledger)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("collection", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    data = build(args.collection)
    args.output.write_bytes(gzip.compress(json.dumps(data, separators=(",", ":")).encode(), mtime=0))
