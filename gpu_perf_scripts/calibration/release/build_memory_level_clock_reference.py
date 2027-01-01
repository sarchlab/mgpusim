"""Replace the Memory-Level Bandwidth cases of the wave-clock reference with the 2027-01-01 capture."""

import argparse
import csv
import gzip
import io
import json
from itertools import product
from pathlib import Path
from statistics import median

import wave_reference
from build_empty_streams_reference import csv_rows, lines, load
from build_reference import write
from build_store_ack_reference import validate_clock

BENCH = "memory_level_bandwidth"
REVISION = "804e034847582e6cb69679907bd5284d10d81216"
HERE = Path(__file__).resolve().parent
REFERENCE = HERE / "mi300x-wave-clock.json.gz"
READINGS = HERE / "memory-level-bandwidth/wave-clock.csv.gz"
PARAMETERS = ("operation", "cache_policy", "burst", "workgroups", "working_set_mib")
FIELDS = (*PARAMETERS, "passes", "repetition", "source_sha256", "object_sha256", "ns")
REPETITIONS = range(1, 6)
# One working set each for L2, MALL and HBM, and two pass counts for the slope that the report charts.
CONFIGURATIONS = list(product(("read", "write"), ("default", "device_scope"), (8, 32), (1, 32, 64, 128, 304),
                              (8, 128, 320), (1, 4)))


def capture(root):
    """Yield one row per process of a GPU Benchmarks collection."""
    meta = load(root / "collection.json")
    validate_clock(root.parent / "clocks.jsonl")
    if (meta["benchmark_revision"], meta["timer"], meta["repetitions"]) != (REVISION, "wave-clock", 5):
        raise ValueError("Expected a five-process wave-clock capture at the pinned revision")
    plan = {case["case"]: case for case in load(root / "plan.json")}
    for run in lines(root / "runs.jsonl"):
        case = plan[run["case"]]
        params = [case["parameters"][name] for name in PARAMETERS]
        if run["status"] != "ok" or case["parameters"]["vector_add_warmup"] != "false":
            raise ValueError(f"Unusable process {run}")
        trace, = run["traces"]
        # The other two dispatches are the runtime's copies of the buffers.
        row, = (r for r in csv_rows(root / run["trace_dir"] / trace) if r["Kernel_Symbol"].startswith(BENCH))
        if int(row["Grid_Size_X"]) != 256 * case["parameters"]["workgroups"]:
            raise ValueError(f"Unexpected launch size in {run}")
        yield dict(zip(FIELDS, (*params, case["x"], run["rep"], row["Source_SHA256"], row["Object_SHA256"],
                                row["Duration_ns"]), strict=True))


def readings(path):
    """Return the identity and the five durations of every configuration."""
    runs = {}
    with gzip.open(path, "rt", newline="") as file:
        for row in csv.DictReader(file):
            key = (row["operation"], row["cache_policy"], *(int(row[name]) for name in FIELDS[2:6]))
            identity, times = runs.setdefault(key, ((row["source_sha256"], row["object_sha256"]), {}))
            repetition, ns = int(row["repetition"]), int(row["ns"])
            if identity != (row["source_sha256"], row["object_sha256"]) or repetition in times or ns <= 0:
                raise ValueError(f"Invalid reading {row}")
            times[repetition] = ns
    if runs.keys() != set(CONFIGURATIONS) or any(times.keys() != set(REPETITIONS) for _, times in runs.values()):
        raise ValueError("Expected five readings of every configuration")
    return {key: (identity, list(times.values())) for key, (identity, times) in runs.items()}


def replace(series, measured):
    """Keep the measured cases with their new medians. All other benchmarks stay as they are."""
    found = set()
    for row in series:
        if row["benchmark"] == BENCH:
            cases = []
            for case in row["cases"]:
                key = (*(row["parameters"][name] for name in PARAMETERS), case["x"])
                if key not in measured:
                    continue
                identity, times = measured[key]
                entry, = wave_reference.manifest(case["wave_clock"])
                if identity != (entry["source_sha256"], entry["object_sha256"]):
                    raise ValueError(f"The capture of {key} used another kernel")
                launch, = case["launches"]
                cases.append(dict(case, launches=[[*launch[:-1], median(times)]]))
                found.add(key)
            if not cases:
                continue
            row = dict(row, cases=cases)
        yield row
    if found != measured.keys():
        raise ValueError("The reference lacks measured configurations")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--collection", type=Path, help="import this GPU Benchmarks collection first")
    args = parser.parse_args()
    if args.collection:
        text = io.StringIO()
        writer = csv.DictWriter(text, FIELDS, lineterminator="\n")
        writer.writeheader()
        writer.writerows(capture(args.collection))
        READINGS.write_bytes(gzip.compress(text.getvalue().encode(), mtime=0))
    data = json.loads(gzip.decompress(REFERENCE.read_bytes()))
    data["collectors"][BENCH] = REVISION
    data["series"] = list(replace(data["series"], readings(READINGS)))
    write(REFERENCE, data)


if __name__ == "__main__":
    main()
