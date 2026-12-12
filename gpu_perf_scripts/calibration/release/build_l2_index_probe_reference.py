"""Build the MI300X reference from verified, counter-free L2 probe dispatches."""

import argparse
import csv
import gzip
from hashlib import sha256
from io import StringIO
from itertools import product
from pathlib import Path
from statistics import median

from build_reference import write

SAMPLE = "l2_index_probe"
FIRST_CASE = 2_100_001
ROOT = Path(__file__).resolve().parent
OBJECT = ROOT.parents[2] / "amd/benchmarks/microbench/l2indexprobe/l2_index_probe.hsaco"
DISPATCHES = ROOT / "mi300x-l2-index-probe-dispatches.csv.gz"
REFERENCE = ROOT / "mi300x-l2-index-probe.json.gz"


def configurations():
    return product(("modulo", "xor", "spread"), ("single", "tile", "tile_shifted"), range(1, 25))


def expected(pattern, layout, count):
    """Return step count, first offset, final offset and wrapping checksum."""
    tile = layout != "single"
    start = 131072 if layout == "tile_shifted" else 0
    steps = 8193 if tile else 2049
    low = {"modulo": [0] * count, "xor": [i & ~int(tile) for i in range(count)],
           "spread": [2 * i for i in range(count)]}[pattern]
    offsets = [start + (128 * i + low[i]) * 2048 + j * 128
               for j in range(32 if tile else 1) for i in range(count)]
    rounds, last = divmod(steps, len(offsets))
    checksum = rounds * sum(offsets) + sum(offsets[1:last + 1])
    return steps, start, offsets[last], checksum % 2**32


def build_series(rows):
    samples = {key: {} for key in configurations()}
    for row in rows:
        key = row["pattern"], row["layout"], int(row["base_count"])
        rep, ns = int(row["repetition"]), int(row["ns"])
        if key not in samples or row["kernel"] != SAMPLE or (int(row["grid_x"]), int(row["workgroup_x"])) != (1, 1):
            raise ValueError(f"Unexpected dispatch at {key}, repetition {rep}")
        if rep not in range(1, 8) or rep in samples[key]:
            raise ValueError(f"Unexpected or duplicate repetition {rep} at {key}")
        if ns <= 0 or int(row["end_ns"]) - int(row["start_ns"]) != ns:
            raise ValueError(f"Invalid duration at {key}, repetition {rep}")
        if tuple(int(row[k]) for k in ("steps", "start", "last", "checksum")) != expected(*key):
            raise ValueError(f"Invalid walk at {key}, repetition {rep}")
        samples[key][rep] = ns

    series = {}
    for case, (key, reps) in enumerate(samples.items(), FIRST_CASE):
        if len(reps) != 7:
            raise ValueError(f"Expected seven traces at {key}, got {len(reps)}")
        pattern, layout, count = key
        params = dict(pattern=pattern, layout=layout)
        row = series.setdefault((pattern, layout), dict(benchmark=SAMPLE, sample=SAMPLE, kind="micro",
                                                        axis="base_count", parameters=params, cases=[]))
        times = [reps[r] for r in range(1, 8)]
        args = [f"-pattern={pattern}", f"-layout={layout}", f"-base-count={count}"]
        row["cases"].append(dict(case=case, x=count, args=args, repetitions=7, clock_warmup="vector_add",
                                 measured_ns=times, launches=[[SAMPLE, 1, 1, 1, 1, 1, 1, median(times)]]))
    return list(series.values())


def build_reference(revision):
    raw = gzip.decompress(DISPATCHES.read_bytes())
    return dict(benchmark_revision=revision, code_object_sha256=sha256(OBJECT.read_bytes()).hexdigest(),
                dispatches_sha256=sha256(raw).hexdigest(), device="AMD Instinct MI300X",
                requested_core_clock_mhz=1680, vector_add_warmup=True,
                timer="Median of seven counter-free rocprofv3 --kernel-trace dispatch durations",
                series=build_series(csv.DictReader(StringIO(raw.decode("ascii")))))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--revision", required=True, help="gpu_benchmarks commit used for the measurements")
    write(REFERENCE, build_reference(parser.parse_args().revision))
