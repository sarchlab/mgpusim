"""Build the global-memory concurrency reference from rocprofv3 trace-only archives."""

import argparse
import csv
import hashlib
import io
import json
import statistics
import tarfile
from itertools import product
from pathlib import Path

from build_reference import write

SAMPLE = "global_memory_concurrency"
OPERATIONS = ("read", "write", "control_read", "control_write")
GRIDS = ("fixed8", "fixed64", "fixed256", "cfd5")
SIZES = sorted({*(2**n for n in range(16, 25)), 1500160, 3000320,
                *(n * 2**20 for n in range(24, 129, 8))})
DIMENSIONS = [f"{kind}_Size_{dim}" for kind in ("Grid", "Workgroup") for dim in "XYZ"]


def read_archive(path):
    specs = []
    traces = {}
    passes = {}
    with tarfile.open(path, "r|gz") as archive:
        for entry in archive:
            parts = Path(entry.name).parts
            if entry.name == "case-spec.json":
                specs = json.load(archive.extractfile(entry))["cases"]
            elif entry.name == "evidence/passes.jsonl":
                for line in archive.extractfile(entry):
                    p = json.loads(line)
                    if p["tag"] == "time" and p["ok"]:
                        key = (p["case"], p["pass_id"])
                        if (key in passes or p["values"] or p["rc"] != 0
                                or p["pass_id"] != f"time-{p['rep']}"):
                            raise ValueError(f"Invalid trace-only pass {key}")
                        passes[key] = p
            elif (len(parts) == 5 and parts[0] == "evidence" and parts[2].startswith("time-")
                  and parts[-1].endswith("_kernel_trace.csv")):
                key = (parts[1], parts[2])
                rows = csv.DictReader(io.StringIO(archive.extractfile(entry).read().decode()))
                if key in traces:
                    raise ValueError(f"Duplicate kernel trace {key}")
                traces[key] = [r for r in rows if r["Kernel_Name"].startswith("global_memory_")]

    expected = {(s["case"], f"time-{i}") for s in specs for i in range(7)}
    if passes.keys() != expected:
        raise ValueError(f"{path}: missing or unexpected successful repetitions")

    for s in specs:
        times, shapes = [], set()
        kernel = f"global_memory_{s['op']}"
        for i in range(7):
            key = (s["case"], f"time-{i}")
            (row,) = traces[key]
            elapsed = int(row["End_Timestamp"]) - int(row["Start_Timestamp"])
            if (row["Kernel_Name"] != kernel or passes[key]["kernels"] != [kernel]
                    or elapsed <= 0 or elapsed != passes[key]["kernel_ns"]
                    or s["env"]["BENCH_PARAM_vector_add_warmup"] != "false"):
                raise ValueError(f"Unexpected timed dispatch {key}")
            shapes.add(tuple(int(row[d]) for d in DIMENSIONS))
            times.append(elapsed)
        (shape,) = shapes
        yield (s["op"], s["grid"], s["bytes"]), [kernel, *shape, statistics.median(times)]


def build(archives):
    measurements = {}
    for archive in archives:
        for key, launch in read_archive(archive):
            if key in measurements:
                raise ValueError(f"Duplicate case {key}")
            measurements[key] = launch
    if measurements.keys() != set(product(OPERATIONS, GRIDS, SIZES)):
        raise ValueError("Expected every operation, grid, and payload size")

    series = []
    case_id = 700000
    for operation, grid in product(OPERATIONS, GRIDS):
        cases = []
        for size in SIZES:
            case_id += 1
            cases.append(dict(
                case=case_id, x=size, repetitions=7,
                args=[f"-operation={operation}", f"-grid={grid}", f"-payload-bytes={size}"],
                launches=[measurements[operation, grid, size]],
            ))
        series.append(dict(benchmark=SAMPLE, sample=SAMPLE, kind="micro", axis="payload_bytes",
                           parameters=dict(operation=operation, grid=grid), cases=cases))
    return dict(series=series, sources_sha256=[
        hashlib.sha256(path.read_bytes()).hexdigest() for path in archives
    ])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archives", type=Path, nargs=2, metavar="ARCHIVE")
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    write(args.output, build(args.archives))
