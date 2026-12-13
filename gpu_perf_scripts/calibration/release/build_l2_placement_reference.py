"""Import the measured L2 placement cohorts, preserving all seven independent slots."""

import argparse
import csv
import gzip
from hashlib import sha256
from io import StringIO
from itertools import product
from statistics import median

from build_l2_index_probe_reference import OBJECT, ROOT, SAMPLE
from build_reference import write

BENCHMARK = "l2_index_placement"
COUNTS = (*range(56, 81), 96, 112, 128)
COHORTS = tuple(product(("tile", "tile_shifted"), ("fast", "slow")))
DISPATCHES = ROOT / "mi300x-l2-placement-dispatches.csv.gz"
REFERENCE = ROOT / "mi300x-l2-placement.json.gz"


def collect(rows):
    """Each process holds the same VA and pair of slots for its entire sweep."""
    samples = {(*group, n): {} for group in COHORTS for n in COUNTS}
    addresses, slots = {}, {}
    for row in rows:
        layout, placement = row["layout"], row["placement"]
        key = layout, placement, int(row["base_count"])
        rep, slot, va = int(row["rep"]), int(row["slot"]), int(row["va"], 0)
        ns = int(row["ns"])
        if (key not in samples or row["benchmark"] != BENCHMARK or row["pattern"] != "xor"
                or int(row["steps"]) != 65537 or row["vector_add_warmup"].lower() != "true"
                or row["kernel"] != SAMPLE or row["verification"] != "offset_and_sum_v1"
                or any(int(row[f"{prefix}_{axis}"]) != 1 for prefix in ("grid", "workgroup") for axis in "xyz")):
            raise ValueError(f"Unexpected dispatch at {key}, repetition {rep}")
        if rep not in range(1, 8) or rep in samples[key]:
            raise ValueError(f"Unexpected or duplicate repetition {rep} at {key}")
        if ns <= 0 or int(row["end_ns"]) - int(row["start_ns"]) != ns:
            raise ValueError(f"Invalid duration at {key}, repetition {rep}")
        if va <= 0 or va % (64 << 20) or addresses.setdefault((layout, rep), va) != va:
            raise ValueError(f"Invalid or changing VA at {key}, repetition {rep}")
        if slot not in range(32) or slots.setdefault((layout, placement, rep), slot) != slot:
            raise ValueError(f"Invalid or changing slot at {key}, repetition {rep}")
        samples[key][rep] = ns
    if any(len(times) != 7 for times in samples.values()):
        raise ValueError("Expected seven traces per placement and base count")
    return samples, slots


def build_series(rows):
    samples, slots = collect(rows)
    series = []
    for layout, placement in COHORTS:
        # Take one observed slot per curve. The label has no timing semantics.
        anchor = samples[layout, placement, 128]
        rep = sorted(anchor, key=lambda r: (anchor[r], r))[3]
        choices = [slots[layout, placement, r] for r in range(1, 8)]
        slot = choices[rep - 1]
        params = dict(pattern="xor", layout=layout, placement=placement)
        cases = []
        for n in COUNTS:
            times = [samples[layout, placement, n][r] for r in range(1, 8)]
            args = ["-pattern=xor", f"-layout={layout}", f"-base-count={n}",
                    f"-placement={placement}", f"-slot={slot}"]
            cases.append(dict(case=2_101_001 + len(series) * len(COUNTS) + len(cases),
                              x=n, args=args, repetitions=7, clock_warmup="vector_add",
                              measured_ns=times, launches=[[SAMPLE, 1, 1, 1, 1, 1, 1, median(times)]]))
        series.append(dict(benchmark=BENCHMARK, sample=SAMPLE, kind="micro", axis="base_count",
                           parameters=params, cases=cases, measured_slots=choices, replay_rep=rep))
    return series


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
