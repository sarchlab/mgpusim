"""Import the two ordered wave-clock spans for each MI300X GEMM setup layout."""

import argparse
import gzip
import json
from itertools import product
from pathlib import Path
from statistics import median

from build_empty_streams_reference import csv_rows, digest, lines, load, pack_image
from build_store_ack_reference import validate_clock
from empty_streams import valid_ns

BENCH = "instruction_fetch_layout"
REVISION = "25fecfc8e81f45ec1a30c97e94661131246720f3"
SOURCE = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench/instructionfetchlayout" / (BENCH + ".hsaco")
SHIFTS = (0, 64, 128, 256, 508, 512, 516, 768)
GROUPS = (1, 16)
REPS = range(1, 6)


def read_process(root, run, symbol, params):
    folder = f'dispatch/{BENCH}/{run["case"]}/{run["rep"]}'
    if run["trace_dir"] != folder or run["traces"] != ["clock_kernel_trace.csv"] or run["status"] != "ok":
        raise ValueError(f"Bad process record for {folder}")
    directory = root / folder
    event, = (r for r in lines(directory/"benchmark.jsonl") if r["type"] == "kernel")
    expected = dict(params, vector_add_warmup=False, verification="setup_flags_v1")
    if event["name"] != symbol or event["iter"] != 0 or event["params"] != expected:
        raise ValueError(f"Incorrect benchmark or verification in {folder}")

    rows = list(csv_rows(directory / "clock_kernel_trace.csv"))
    if len(rows) != 2 or len({(r["Agent_Id"], r["Queue_Id"]) for r in rows}) != 1:
        raise ValueError(f"Expected two dispatches on one queue in {folder}")
    for i, row in enumerate(rows, 1):
        shape = [int(row[f"{key}_Size_{d}"]) for key in ("Grid", "Workgroup") for d in "XYZ"]
        if (int(row["Dispatch_Id"]) != i or row["Kernel_Symbol"] != symbol or row["Kernel_Name"] != symbol
                or row["GPU_Arch"] != "gfx942" or shape != [256 * params["workgroups"], 1, 1, 256, 1, 1]
                or int(row["Group_Segment_Size"]) or int(row["Private_Segment_Size"])
                or row["Kernarg_Storage"] != "gpu-coarse" or row["Wave_Log_Storage"] != "gpu-coarse"
                or not valid_ns(int(row["Duration_ns"]))):
            raise ValueError(f"Invalid dispatch {i} in {folder}")
    return rows


def build(root):
    meta = load(root / "collection.json")
    clocks = root.parent / "clocks.jsonl"
    validate_clock(clocks)
    if (meta["benchmark_revision"] != REVISION or meta["cpu_verification"] != "on"
            or meta["timer"] != "wave-clock" or meta["repetitions"] != len(REPS)):
        raise ValueError("Expected verified five-process wave-clock capture at the pinned revision")
    plan = load(root / "plan.json")
    runs = list(lines(root / "runs.jsonl"))
    records = {(r["case"], r["rep"]): r for r in runs}
    expected = set(product(range(1, len(SHIFTS)*len(GROUPS)+1), REPS))
    if len(records) != len(runs) or records.keys() != expected:
        raise ValueError("Duplicate or missing runs")

    medians = iter(lines(root / "medians.jsonl"))
    src = digest(SOURCE)
    groups, images = {}, {}
    for i, (case, (shift, count)) in enumerate(zip(plan, product(SHIFTS, GROUPS), strict=True), 1):
        fixed = dict(workgroups=count, waves_per_group=4, launch_count=2)
        if case != dict(case=i, benchmark=BENCH, tier=1, axis="shift_bytes", x=shift,
                        parameters=dict(fixed, vector_add_warmup="false")):
            raise ValueError(f"Invalid plan at case {i}")
        symbol = f"{BENCH}_{shift}"
        traces = [read_process(root, records[i, rep], symbol, dict(fixed, shift_bytes=shift)) for rep in REPS]
        obj = traces[0][0]["Object_SHA256"]
        if symbol not in images:
            images[symbol] = pack_image(root.parent / "objects", symbol, obj, src)
        if any((r["Source_SHA256"], r["Object_SHA256"]) != (src, images[symbol]["sha256"])
               for pair in traces for r in pair):
            raise ValueError(f"Changed code object for {symbol}")
        dispatch = dict(kernel_symbol=symbol, source_sha256=src, object_sha256=obj, grid=[256*count, 1, 1],
                        workgroup=[256, 1, 1], private_segment_size=0, group_segment_size=0,
                        kernarg_storage="gpu-coarse", wave_log_storage="gpu-coarse")
        launches = []
        for j, rows in enumerate(zip(*traces, strict=True), 1):
            ns = median(int(r["Duration_ns"]) for r in rows)
            entry = dict(dispatch, kernel=symbol, gpu_arch="gfx942", queue=0, timer="wave-clock",
                         benchmark=BENCH, case=i, launch=j, repetitions=len(REPS), duration_ns=ns)
            if entry != next(medians, None):
                raise ValueError(f"Inconsistent median at case {i}, dispatch {j}")
            launches.append([BENCH, *dispatch["grid"], *dispatch["workgroup"], ns])

        # Keep one curve per grid, retaining launch indices 1 and 2 and the exact symbol in the replay.
        series = groups.setdefault(count, dict(benchmark=BENCH, sample=BENCH, kind="micro", axis="shift_bytes",
                                               parameters=fixed, kernel_symbols={}, cases=[]))
        series["kernel_symbols"][symbol] = BENCH
        args = [f"-shift-bytes={shift}", f"-workgroups={count}", "-waves-per-group=4", "-launch-count=2"]
        clock = dict(inline=BENCH, launches=[dispatch, dispatch], images={symbol: images[symbol]})
        series["cases"].append(dict(case=i, x=shift, args=args, repetitions=len(REPS),
                                    vector_add_warmup=False, launches=launches, wave_clock=clock))
    if next(medians, None) is not None:
        raise ValueError("Extra dispatch median")
    hashes = {f: digest(root/f) for f in ("collection.json", "plan.json", "runs.jsonl", "medians.jsonl")}
    hashes["clocks.jsonl"] = digest(clocks)
    return dict(series=list(groups.values()), revision=REVISION, hashes=hashes)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("collection", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    data = build(args.collection)
    args.output.write_bytes(gzip.compress(json.dumps(data, separators=(",", ":")).encode(), mtime=0))
