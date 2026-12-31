"""Import a fixed-stream gpu_benchmarks MI300X Empty Kernel capture."""

import argparse
import base64
import csv
import gzip
import hashlib
import json
import re
from collections import defaultdict
from pathlib import Path
from statistics import median

from build_empty_kernel_relaunch_reference import HIP_FENCE_HEADERS, SEQUENCES
from build_reference import SIZES
from empty_streams import ABI, ARCH, Config, FORMAT, NAMES, STREAMS, SYMBOL, catalog, series, valid_ns

SOURCE = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench/emptykernel/kernels_sequence_gfx942.hsaco"
REPS = range(1, 6)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def load(path):
    return json.loads(path.read_bytes())


def csv_rows(path):
    with path.open(newline="") as file:
        yield from csv.DictReader(file)


def lines(path):
    with path.open() as file:
        for line in file:
            yield json.loads(line)


def pack_image(objects, symbol, sha, source):
    if not re.fullmatch("[a-f0-9]{64}", sha):
        raise ValueError("Invalid image hash")
    meta = objects / (sha + ".json")
    obj = objects / (sha + ".hsaco")
    m = load(meta)
    if (m["source_sha256"] != source or m["sha256"] != sha or digest(obj) != sha
            or m["kernel"] != symbol or m["abi"] != ABI or m["arch"] != ARCH
            or m["wave_log_storage"] != "gpu-coarse"
            or not re.fullmatch("[a-f0-9]{64}", m["generator"]) or type(m["descriptor"]) is not int):
        raise ValueError(f"Wrong ELF or clock metadata for {symbol}")
    idx = objects / f'{source}-{m["descriptor"]}-{m["generator"]}.idx'
    expected = [source, m["descriptor"], ARCH, m["generator"], sha, m["copy_size"], m["original_size"],
                m["trailer_offset"], m["kernarg_size"], m["alignment"], symbol + ".kd"]
    if idx.read_text().split() != list(map(str, expected)):
        raise ValueError(f"Wrong image index for {symbol}")
    files = {p.name: base64.b64encode(gzip.compress(p.read_bytes(), mtime=0)).decode()
             for p in (obj, meta, idx)}
    return dict(sha256=sha, source_sha256=source, files=files)


def single_runs(root):
    """Map subset-local IDs to original single-launch plan entries."""
    plan = load(root / "plan.json")
    catalog_ids = list(catalog())
    configs, ids = {}, {}
    for i, entry in enumerate(plan, 1):
        params = entry["parameters"]
        cfg = Config(entry["x"], params["block_size"], params["stream_index"])
        original = entry.get("source_case", i)
        if (entry["case"] != i or entry["benchmark"] != "empty_kernel" or entry["axis"] != "num_blocks"
                or params["vector_add_warmup"] != "false" or not 1 <= original <= len(catalog_ids)
                or cfg != catalog_ids[original-1] or original in ids):
            raise ValueError(f"Invalid single-launch plan entry {i}")
        configs[i] = ids[original] = cfg
    for run in lines(root / "runs.jsonl"):
        if run["status"] != "ok" or run["traces"] != ["clock_kernel_trace.csv"]:
            raise ValueError("Incomplete single-launch process")
        cfg = configs[run["case"]]
        rep = run["rep"]
        path = root / run["trace_dir"]
        if (path.parent != root / "dispatch/empty_kernel" / str(run["case"])
                or not re.fullmatch(f"{rep}(-retry-[0-9]+)?", path.name)):
            raise ValueError("Mismatched single-launch trace")
        yield cfg, rep, path / "clock_kernel_trace.csv"


def from_csv(row):
    return Config(int(row["num_blocks"]), int(row["block_size"]), int(row["stream_index"]),
                  row["sync_mode"], 3, row.get("launch_sequence", ""), row.get("fence_scope", ""))


def verify_scopes(root, meta):
    evidence = root / "fence-packet-check"
    proof = load(evidence / "verified.json")
    expected = {(scope, mode, seq, q) for scope in (*HIP_FENCE_HEADERS, "default")
                for mode in ("each", "end") for seq in SEQUENCES for q in STREAMS}
    if (proof["binary_sha256"] != meta["binary_sha256"] or proof["vector_add_warmup"] is not False):
        raise ValueError("Wrong executable or warmup in HIP scope check")
    for check in proof["checks"]:
        key = check["scope"], check["sync_mode"], check["launch_sequence"], check["stream_index"]
        header = HIP_FENCE_HEADERS.get(check["scope"], HIP_FENCE_HEADERS["agent"])
        if (key not in expected or check["headers"] != [header]*3 or Path(check["log"]).name != check["log"]
                or digest(evidence / check["log"]) != check["sha256"]):
            raise ValueError(f"Invalid HIP scope proof for {key}")
        expected.remove(key)
    if expected:
        raise ValueError("Incomplete HIP scope proof")


def triple_plan(root, pilot):
    if pilot and not (root / "metadata.json").exists():
        return load(root / "cases.json"), None
    meta = load(root / "metadata.json")
    if ("MI300X" not in meta["gpu"] or meta["timer"] != "wave-clock"
            or meta["repetitions"] != 5 or meta["vector_add_warmup"] is not False
            or not re.fullmatch("[a-f0-9]{64}", meta.get("binary_sha256", ""))):
        raise ValueError(f"Incorrect {root.name} capture protocol or executable hash")
    if root.name == "sequences":
        verify_scopes(root, meta)
    return meta["cases"], meta["binary_sha256"]


def triple_runs(root, cases):
    sequences = root.name == "sequences"
    planned = {Config(**dict(row, launch_count=3)) for row in cases}
    if len(planned) != len(cases) or any(row.get("launch_count", 3) != 3 for row in cases):
        raise ValueError("Duplicate plan entry or wrong launch count")
    seen = set()
    for row in csv_rows(root / "lineage.csv"):
        cfg = from_csv(row)
        rep = int(row["repetition"])
        mode = f"{cfg.sync_mode}_{cfg.launch_sequence}_{cfg.fence_scope}" if sequences else f"3_{cfg.sync_mode}"
        directory = root / f"{cfg.num_blocks}_{cfg.block_size}_{mode}_s{cfg.stream_index}-r{rep}"
        trace = directory / "clock_kernel_trace.csv"
        if (cfg not in planned or bool(cfg.launch_sequence) != sequences or row["source"] != "native_three"
                or int(row["measured_launch_count"]) != 3 or int(row.get("launch_count", 3)) != 3
                or row["trace_file"] != str(trace.relative_to(root)) or digest(trace) != row["trace_sha256"]
                or digest(directory / "queue_order.csv") != row["queue_order_sha256"]):
            raise ValueError(f"Invalid relaunch trace lineage for {cfg}")
        seen.add(cfg)
        yield cfg, rep, trace
    if seen != planned:
        raise ValueError("Missing relaunch recordings")


def read_trace(path, cfg, images, objects, source):
    with (path.parent / "queue_order.csv").open(newline="") as file:
        queues = [tuple(row) for row in csv.reader(file)]
    if (cfg.stream_index not in STREAMS or len(queues) != 8 or len(set(queues)) != 8
            or any(len(q) != 2 or q[0] != queues[0][0] or not q[1].isdigit() for q in queues)):
        raise ValueError(f"Invalid queue order in {path}")
    spans = []
    for i, (token, row) in enumerate(zip(cfg.sequence(), csv_rows(path), strict=True), 1):
        symbol = SYMBOL[token]
        sha = row["Object_SHA256"]
        if symbol not in images:
            images[symbol] = pack_image(objects, symbol, sha, source)
        ns = int(row["Duration_ns"])
        if (int(row["Dispatch_Id"]) != i or row["Kernel_Symbol"] != symbol or row["Kernel_Name"] != NAMES[symbol]
                or row["Source_SHA256"] != source or sha != images[symbol]["sha256"]
                or row["GPU_Arch"] != ARCH or row["Wave_Log_Storage"] != "gpu-coarse"
                or row["Kernarg_Storage"] != "gpu-coarse" or row["Private_Segment_Size"] != "0"
                or row["Group_Segment_Size"] != "0" or not valid_ns(ns)
                or (row["Agent_Id"], row["Queue_Id"]) != queues[cfg.stream_index-1]
                or [int(row[k]) for k in SIZES] != [cfg.num_blocks*cfg.block_size, 1, 1, cfg.block_size, 1, 1]):
            raise ValueError(f"Invalid Empty Kernel dispatch at {path}, launch {i}")
        spans.append(ns)
    return spans


def build(root, objects, *, pilot=False):
    meta = load(root / "single/collection.json")
    if (meta["timer"] != "wave-clock" or meta["repetitions"] != 5 or meta["cpu_verification"] != "on"
            or not re.fullmatch("[a-f0-9]{40}", meta["benchmark_revision"])):
        raise ValueError("Incorrect single-launch capture protocol")
    source = digest(SOURCE)
    collectors = {"single": {"benchmark_revision": meta["benchmark_revision"]}}
    result = dict(format=FORMAT, gpu="MI300X", collectors=collectors, pilot=pilot,
                  repetitions=5, vector_add_warmup=False, images={}, measurements=[])
    samples = defaultdict(dict)
    sources = [single_runs(root / "single")]
    for name in ("relaunch", "sequences"):
        cases, sha = triple_plan(root / name, pilot)
        if sha is not None:
            collectors[name] = {"binary_sha256": sha}
        sources.append(triple_runs(root / name, cases))
    for runs in sources:
        for cfg, rep, path in runs:
            if rep not in REPS or rep in samples[cfg]:
                raise ValueError(f"Invalid or duplicate repetition for {cfg}")
            samples[cfg][rep] = read_trace(path, cfg, result["images"], objects, source)
    for cfg, repeats in samples.items():
        if len(repeats) != 5:
            raise ValueError(f"Missing repetition for {cfg}")
        spans = [median(values) for values in zip(*repeats.values(), strict=True)]
        result["measurements"].append(dict(config=cfg._asdict(), duration_ns=spans))
    series(result, allow_pilot=pilot)  # Validate the grid and both streams before publication.
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("capture", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--objects", type=Path, required=True)
    parser.add_argument("--pilot", action="store_true", help="paired subsets for local validation only")
    args = parser.parse_args()
    data = build(args.capture, args.objects, pilot=args.pilot)
    args.output.write_bytes(gzip.compress(json.dumps(data, separators=(",", ":")).encode(), mtime=0))
    measurements = data["measurements"]
    print(f"{len(measurements)} configurations, {sum(len(r['duration_ns']) for r in measurements)} launch positions")
