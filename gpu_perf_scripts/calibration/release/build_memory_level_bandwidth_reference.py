"""Build the memory-level bandwidth reference from counter-free target dispatches.

The input holds every repetition of the hardware sweep: 3,240 configurations,
seven rocprofv3 kernel traces each. All of them enter the reference, one series
of three pass counts per operation, cache policy, burst, workgroup count and
working set.

Every pass moves at least 128 MiB, so the release jobs cannot simulate the
whole sweep within their budget; a job records the cases it does not reach as
unstarted. The release planner deals the 1,080 pooled series round-robin over
19 jobs: plan position p goes to job p mod 19, and each job runs its series in
plan order until its budget expires. The order is therefore a priority order:

- Tiers come first to last. Tier 1 holds the headline variants, read with
  device_scope and write with default policy at burst 32, over all working
  sets at 1, 8, 64 and 304 workgroups (120 series). Tier 2 holds the same
  variants at the other five workgroup counts, tiers 3 and 4 do the same for
  read with default policy and write with device_scope, and tier 5 holds every
  burst-8 series.
- A series costs about the MiB it moves, `passes * k * W + 2 * W` per case
  for the kernel, the upload and the download, at SECONDS_PER_MIB of
  simulation time. Within a tier, series are dealt most expensive first to the
  job with the least cost so far, counting earlier tiers, among the jobs with
  a free position in the tier. Each job then runs its share of the tier
  cheapest first.

At the measured rate, tier 1 alone needs 5.5 to 6.3 hours per job, so a job
reaches the end of tier 1 with only the passes-4 cases of its largest working
sets unfinished, and later tiers start only on faster runners.
"""

import argparse
import csv
import gzip
from hashlib import sha256
from io import StringIO
from itertools import product
import math
from pathlib import Path
from statistics import median

from build_reference import write

SAMPLE = "memory_level_bandwidth"
FIRST_CASE = 2_000_001
GROUP_SIZE = 256
VARIANTS = tuple(product(("read", "write"), ("default", "device_scope"), (8, 32)))
WORKGROUPS = (1, 8, 32, 64, 96, 128, 160, 224, 304)
WORKING_SETS_MIB = (2, 4, 8, 16, 24, 32, 48, 64, 96, 128, 192, 256, 320, 384, 512)
PASSES = (1, 2, 4)


JOBS = 19
SECONDS_PER_MIB = 1.455  # Least-squares fit of four simulations, within a factor of 1.8.
HEADLINE = (("read", "device_scope", 32), ("write", "default", 32))
SECONDARY = (("read", "default", 32), ("write", "device_scope", 32))
CORE_WORKGROUPS = (1, 8, 64, 304)


def case_mib(mib, passes):
    """Return the MiB a case moves: its kernel sweeps, the upload and the download."""
    return passes * mib * math.ceil(128 / mib) + 2 * mib


def series_cost(key):
    return sum(case_mib(key[4], passes) for passes in PASSES)


def tier(key):
    """Return the priority tier, from 0, of an (operation, cache_policy, burst, workgroups, MiB) series."""
    variant, core = key[:3], key[3] in CORE_WORKGROUPS
    if variant in HEADLINE:
        return 0 if core else 1
    if variant in SECONDARY:
        return 2 if core else 3
    return 4


def series_order():
    """Return (operation, cache_policy, burst, workgroups, working_set_mib) in reference order."""
    keys = [(*variant, groups, mib) for variant in VARIANTS for groups in WORKGROUPS for mib in WORKING_SETS_MIB]
    loads, order = [0] * JOBS, []
    for level in range(5):
        series = sorted((key for key in keys if tier(key) == level), key=lambda key: (-series_cost(key), key))
        positions = range(len(order), len(order) + len(series))
        free = [sum(p % JOBS == job for p in positions) for job in range(JOBS)]
        shares = [[] for _ in range(JOBS)]
        for key in series:
            job = min((job for job in range(JOBS) if free[job]), key=lambda job: (loads[job], job))
            shares[job].append(key)
            free[job] -= 1
            loads[job] += series_cost(key)
        queues = [iter(sorted(share, key=lambda key: (series_cost(key), key))) for share in shares]
        order += [next(queues[p % JOBS]) for p in positions]
    return order


def configurations():
    """Yield (operation, cache_policy, burst, workgroups, working_set_mib, passes) in case order."""
    for key in series_order():
        for passes in PASSES:
            yield (*key, passes)


def symbol(operation, burst, policy):
    return f"memory_level_bandwidth_{operation}_k{burst}_{policy}"


def observations(rows):
    """Return the seven verified durations of every configuration, in repetition order."""
    plan = set(configurations())
    observed = {key: {} for key in plan}
    for row in rows:
        key = (row["operation"], row["cache_policy"], int(row["burst"]), int(row["workgroups"]),
               int(row["working_set_mib"]), int(row["passes"]))
        rep, ns = int(row["repetition"]), int(row["ns"])
        if key not in plan or row["kernel"] != symbol(key[0], key[2], key[1]):
            raise ValueError(f"Unexpected target dispatch {key}, {row['kernel']}")
        if (int(row["grid_x"]), int(row["workgroup_x"])) != (key[3] * GROUP_SIZE, GROUP_SIZE):
            raise ValueError(f"Unexpected launch geometry at {key}, repetition {rep}")
        if not 1 <= rep <= 7 or rep in observed[key]:
            raise ValueError(f"Unexpected or duplicate repetition {rep} at {key}")
        if ns <= 0 or int(row["end_ns"]) - int(row["start_ns"]) != ns:
            raise ValueError(f"Invalid kernel-trace duration at {key}, repetition {rep}")
        observed[key][rep] = ns
    for key, reps in observed.items():
        if len(reps) != 7:
            raise ValueError(f"Expected seven kernel traces at {key}, got {len(reps)}")
    return {key: [reps[r] for r in range(1, 8)] for key, reps in observed.items()}


def build_series(rows):
    samples = observations(rows)
    series = {}
    for case_id, key in enumerate(configurations(), start=FIRST_CASE):
        operation, policy, burst, groups, mib, passes = key
        params = dict(operation=operation, cache_policy=policy, burst=burst, workgroups=groups,
                      working_set_mib=mib)
        row = series.setdefault(key[:-1], dict(benchmark=SAMPLE, sample=SAMPLE, kind="micro",
                                               axis="passes", parameters=params, cases=[]))
        argv = [f"-{k.replace('_', '-')}={v}" for k, v in {**params, "passes": passes}.items()]
        times = samples[key]
        row["cases"].append(dict(case=case_id, x=passes, args=argv, repetitions=7, clock_warmup="vector_add",
                                 measured_ns=times,
                                 launches=[[symbol(operation, burst, policy), groups * GROUP_SIZE, 1, 1,
                                            GROUP_SIZE, 1, 1, median(times)]]))
    return list(series.values())


def source_bytes(path):
    data = path.read_bytes()
    return gzip.decompress(data) if path.suffix == ".gz" else data


def readings(path):
    with StringIO(source_bytes(path).decode("ascii"), newline="") as source:
        yield from csv.DictReader(source)


def provenance(path, revision, collection_revision):
    starts = sorted(row["started_at"] for row in readings(path))
    return {
        "benchmark_revision": revision,
        "benchmark_pull_request": "sarchlab/gpu_benchmarks#241",
        "collection_revision": collection_revision,
        "collection_note": (
            "The collection ran the collection revision, which named the sc1 policy bypass_l1. "
            "The benchmark revision renamed it device_scope; all eight .text sections are byte-identical, "
            "and the dispatch table uses the new policy and symbol names."
        ),
        "device": "AMD Instinct MI300X VF",
        "rocm_version": "10.2.0",
        "requested_core_clock_mhz": 1680,
        "clock_note": (
            "The minimum and maximum GFX clock limits were both 1680 MHz. The collector samples the clock every "
            "5 s while a collection runs, not synchronized to dispatches; those samples peaked at 1391 MHz and "
            "most likely fell in idle gaps, so they do not show the clock during a dispatch."
        ),
        "vector_add_warmup": True,
        "timer": "Median of seven counter-free rocprofv3 --kernel-trace dispatch durations",
        "collection": {"source": path.name.removesuffix(".gz"), "sha256": sha256(source_bytes(path)).hexdigest(),
                       "first_repetition_start": starts[0], "last_repetition_start": starts[-1]},
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dispatches", type=Path, required=True, help="verified per-repetition dispatch CSV (.gz)")
    parser.add_argument("--revision", required=True, help="GPU Benchmarks commit of the embedded code objects")
    parser.add_argument("--collection-revision", required=True, help="GPU Benchmarks commit the collection ran")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    write(args.output, {**provenance(args.dispatches, args.revision, args.collection_revision),
                        "series": build_series(readings(args.dispatches))})
