"""Build the MI300X H2D overwrite reference from two ordered read probes per trace."""

import argparse
import csv
import gzip
import hashlib
import itertools
import json
from pathlib import Path
from statistics import median

from build_reference import write

STATES = ("gpu_written", "swept")
TARGETS = ("same", "other")
GRIDS = ("cfd5", "fixed8")
SIZES = range(48, 113, 8)
REPS = range(1, 8)
READ = "global_memory_read"
SHAPE_FIELDS = ("grid_x", "grid_y", "grid_z", "group_x", "group_y", "group_z")


def shape(mib, grid):
    pitch = ((mib << 18) + 319) // 320 * 64
    groups = (pitch + 255) // 256 if grid == "cfd5" else 8
    return [groups * 256, 1, 1, 256, 1, 1]


def build(rows):
    times = {}
    for row in rows:
        state, dst, grid = (row[p] for p in ("initial_state", "copy_target", "grid"))
        mib, rep, probe, start, end = (
            int(row[p]) for p in ("payload_mib", "repetition", "read", "start_ns", "end_ns"))
        key = (state, dst, grid, mib, rep, probe)
        if key in times or not 0 < start < end:
            raise ValueError(f"duplicate probe or invalid timestamps: {key}")
        if row["kernel"] != READ or [int(row[p]) for p in SHAPE_FIELDS] != shape(mib, grid):
            raise ValueError(f"unexpected read dispatch: {key}")
        times[key] = start, end
    expected = set(itertools.product(STATES, TARGETS, GRIDS, SIZES, REPS, (1, 2)))
    if times.keys() != expected:
        raise ValueError(f"{len(expected-times.keys())} missing and {len(times.keys()-expected)} extra probes")

    series = []
    for state, dst, grid in itertools.product(STATES, TARGETS, GRIDS):
        cases = []
        for mib in SIZES:
            durations = [[], []]
            for rep in REPS:
                first, second = (times[state, dst, grid, mib, rep, i] for i in (1, 2))
                if second[0] < first[1]:
                    raise ValueError(f"reads overlap or are out of order: {(state, dst, grid, mib, rep)}")
                for group, (start, end) in zip(durations, (first, second)):
                    group.append(end - start)
            setup = [["h2d_prepare", *shape(mib, "cfd5")]]
            if state == "swept":
                setup.append(["h2d_prepare", *shape(768, "cfd5")])
            cases.append(dict(case=1_700_001 + len(series)*len(SIZES) + len(cases),
                x=mib, repetitions=len(REPS), setup_launches=setup,
                args=[f"-payload-mib={mib}", f"-grid={grid}", f"-initial-state={state}", f"-copy-target={dst}"],
                launches=[[READ, *shape(mib, grid), median(samples)] for samples in durations]))
        series.append(dict(benchmark="h2d_overwrite", sample="h2d_overwrite", kind="micro",
            axis="payload_mib", parameters=dict(initial_state=state, copy_target=dst, grid=grid), cases=cases))
    return series


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("rows", type=Path, help="gzip-compressed CSV of verified rocprofv3 probe launches")
    parser.add_argument("output", type=Path)
    parser.add_argument("--measured-elf", type=Path, required=True,
                        help="manifest extracted from the executable used for the hardware timing")
    parser.add_argument("--source-revision", required=True)
    parser.add_argument("--machine", required=True)
    parser.add_argument("--rocm-version", required=True)
    args = parser.parse_args()
    with gzip.open(args.rows, "rt") as file:
        series = build(csv.DictReader(file))
    kernels = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench/globalmemoryconcurrency"
    hashes = {name: hashlib.sha256((kernels / (name + ".hsaco")).read_bytes()).hexdigest()
              for name in ("h2d_prepare", READ)}
    manifest = json.loads(args.measured_elf.read_text())
    measured = {name: manifest["embedded"][name]["sha256"] for name in hashes}
    write(args.output, dict(series=series, source_revision=args.source_revision,
        simulator_object_sha256=hashes, measured_object_sha256=measured,
        measured_executable_sha256=manifest["exe_sha256"], machine=args.machine,
        rocm_version=args.rocm_version, raw_input=dict(name=args.rows.name,
        sha256=hashlib.sha256(args.rows.read_bytes()).hexdigest()), configured_gfx_clock_mhz=1680,
        timing_source="rocprofv3 kernel trace, median of seven independent runs"))
