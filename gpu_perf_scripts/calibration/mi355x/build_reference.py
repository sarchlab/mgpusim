"""Reduce a private MI355X collection to the overlapping Tier 1 and 2 cases."""

import argparse
import csv
import gzip
import json
from collections import defaultdict
from pathlib import Path

import numpy as np

HERE = Path(__file__).resolve().parent
TEMPLATES = ("v1.2", "code-fetch-latency", "empty-kernel")
REVISION = "508b9eb2fcded9779d7cd73b6032225a2376bd49"
REPS = 7
TARGET_MHZ = 1875
DIMS = [f"{kind}_Size_{axis}" for kind in ("Grid", "Workgroup") for axis in "XYZ"]
RESOURCES = ["VGPR_Count", "Accum_VGPR_Count", "SGPR_Count", "LDS_Block_Size", "Scratch_Size"]


def config_key(row):
    params = dict(row["parameters"])
    if row["benchmark"] == "memory_bandwidth":
        params["use_pinned_memory"] = str(params["use_pinned_memory"]).lower()
    return row["axis"], row["x"], tuple(sorted(params.items()))


def collection(directory, benchmark, tier):
    info = json.loads((directory / "collection.json").read_text())
    if (info["benchmark_revision"] != REVISION or info["repetitions"] != REPS
            or info["timer"] != "rocprofv3 --kernel-trace" or info["cpu_verification"] != "off"
            or info["platform"]["compiler"] != "HIP version: 7.2.53211-97f5574fe2"
            or "rocm_version: 7.2.4" not in info["rocprof_version"]):
        raise ValueError(f"unexpected collection metadata for {benchmark}")
    cases = {}
    for row in json.loads((directory / "plan.json").read_text()):
        if row["benchmark"] != benchmark or row["tier"] != tier:
            raise ValueError(f"invalid plan for {benchmark}")
        if row["parameters"].pop("vector_add_warmup", None) != "true":
            continue
        key = config_key(row)
        if key in cases:
            raise ValueError(f"ambiguous configuration {key}")
        cases[key] = row["case"]
    runs = defaultdict(dict)
    with (directory / "runs.jsonl").open() as log:
        for row in map(json.loads, log):
            case, rep = row["case"], row["rep"]
            if rep in runs[case]:
                raise ValueError(f"duplicate {benchmark} {case=} {rep=}")
            if row["status"] != "ok" or len(row["traces"]) != 1:
                runs[case][rep] = None
            else:
                runs[case][rep] = directory / row["trace_dir"] / row["traces"][0]
    return cases, runs


def trace(path, benchmark, expected):
    with path.with_name(path.name.replace("kernel_trace", "agent_info")).open() as file:
        devices = {f"Agent {a['Node_Id']}" for a in csv.DictReader(file)
                   if a["Name"] == "gfx950" and a["Product_Name"] == "AMD Instinct MI355X"}
    symbols = {launch[0] for launch in expected}
    events = []
    warmers = []
    queues = set()
    with path.open() as file:
        for row in csv.DictReader(file):
            name = row["Kernel_Name"]
            if name.partition("(")[0] == "bench_warmer_kernel":
                warmers.append((row["Agent_Id"], int(row["End_Timestamp"])))
            if name not in symbols:
                continue
            queues.add((row["Agent_Id"], row["Queue_Id"]))
            shape = (name, *(int(row[field]) for field in DIMS))
            resources = tuple(int(row[field]) for field in RESOURCES)
            start, end = int(row["Start_Timestamp"]), int(row["End_Timestamp"])
            if end <= start:
                raise ValueError(f"invalid dispatch timestamps in {path}")
            events.append((int(row["Dispatch_Id"]), shape, resources, start, end))
    if len(queues) != 1 or len({e[0] for e in events}) != len(events):
        raise ValueError(f"ambiguous dispatch order in {path}")
    (device, _), = queues
    start = min(e[3] for e in events)
    if device not in devices or not any(d == device and t <= start for d, t in warmers):
        raise ValueError(f"unexpected device or missing vector warmup in {path}")
    events.sort()  # dispatch ID, since neighboring start timestamps can invert
    if benchmark == "pointer_chasing_scalar":
        if len(events) != 2 or events[0][1:3] != events[1][1:3]:
            raise ValueError(f"expected a same-kernel primer in {path}")
        events = events[1:]
    return events


def grid_match(benchmark, expected, observed):
    if observed == expected:
        return "exact"
    if (benchmark == "memory_bandwidth" and expected == [("__amd_rocclr_copyBuffer", 155648, 1, 1, 512, 1, 1)]
            and observed == [("__amd_rocclr_copyBuffer", 131072, 1, 1, 512, 1, 1)]):
        return "different_grid"
    raise ValueError(f"unexpected dispatch signature for {benchmark}")


class Clocks:
    """Piecewise linear interpolation of sampled mean GFXCLK, on the boot time axis."""

    def __init__(self, samples):
        self.t, self.mhz = map(np.array, zip(*sorted(samples)))
        self.dt = np.diff(self.t)
        if (np.any(self.dt <= 0) or not np.all(np.isfinite(self.mhz)) or np.any(self.mhz <= 0)):
            raise ValueError("invalid clock samples")
        self.area = np.r_[0., np.cumsum(self.dt * (self.mhz[:-1] + self.mhz[1:]) / 2)]

    @classmethod
    def read(cls, directory):
        samples = []
        for path in directory.glob("*.csv.gz"):
            with gzip.open(path, "rt") as f:
                samples.extend((int(r["t_boot_ns"]), float(r["gfxclk_mean"])) for r in csv.DictReader(f))
        return cls(samples)

    def integral(self, x, i):
        dx = x - self.t[i]
        return self.area[i] + dx * (self.mhz[i] + .5 * dx * (self.mhz[i+1] - self.mhz[i]) / self.dt[i])

    def estimate(self, start, end):
        # Rows are repetitions, columns are dispatch positions.
        ns = end - start
        left = self.t.searchsorted(start, side="right") - 1
        right = self.t.searchsorted(end, side="right") - 1
        if left.min() < 0 or right.max() >= len(self.dt) or ns.min() <= 0:
            raise ValueError("nonpositive or unbracketed interval")
        cycles = (self.integral(end, right) - self.integral(start, left)) / 1000
        midpoint = (start + end) // 2
        near = self.t.searchsorted(midpoint)
        near -= (midpoint - self.t[near-1] < self.t[near] - midpoint).astype(int)
        counts = self.t.searchsorted(end) - self.t.searchsorted(start)
        estimated = float(np.median(cycles, axis=0).sum())
        return {
            "estimated_cycles": round(estimated, 3),
            "effective_mhz": round(float(estimated * 1000 / np.median(ns, axis=0).sum()), 3),
            "normalized_ns_1875mhz": round(estimated * 1000 / TARGET_MHZ, 3),
            "nearest_sample_cycles": round(float(np.median(ns * self.mhz[near], axis=0).sum()) / 1000, 3),
            "observations": int(counts.sum()),
            "sampled_dispatches": int((counts > 0).sum()),
            "sampled5_dispatches": int((counts >= 5).sum()),
            "time_fraction_hit": round(float(ns[counts > 0].sum() / ns.sum()), 8),
            "median_offset_ns": float(np.median(abs(self.t[near] - midpoint))),
            "max_endpoint_gap_ns": int(max(self.dt[left].max(), self.dt[right].max())),
            "normalized_mad_pct": mad(cycles),
        }


def mad(values):
    totals = values.sum(axis=1)
    center = np.median(totals)
    return round(float(100 * np.median(abs(totals - center)) / center), 5)


def reduce_case(benchmark, old, cid, runs, clocks, resources):
    if set(runs) != set(range(1, REPS+1)) or not all(runs.values()):
        raise ValueError(f"incomplete repetitions for {benchmark} {cid}")
    expected = [tuple(launch[:-1]) for launch in old["launches"]]
    times = []
    for rep in range(1, REPS+1):
        events = trace(runs[rep], benchmark, expected)
        signatures = [(e[1], e[2]) for e in events]
        if rep == 1:
            observed = [e[1] for e in events]
            match = grid_match(benchmark, expected, observed)
            first = signatures
            for shape, counts in first:
                if resources.setdefault(shape[0], counts) != counts:
                    raise ValueError(f"inconsistent trace resources for {shape[0]}")
        elif signatures != first:
            raise ValueError(f"inconsistent dispatches for {benchmark} {cid} rep {rep}")
        times.append([e[3:] for e in events])
    start, end = np.moveaxis(np.array(times), -1, 0)
    ns = end - start
    raw = np.median(ns, axis=0).astype(int).tolist()
    return {
        "case": old["case"], "collection_case": cid, "x": old["x"], "args": old["args"],
        "repetitions": REPS, "mi300x_match": match, "raw_mad_pct": mad(ns),
        "launches": [[*shape, duration] for shape, duration in zip(observed, raw)],
        "clock_estimate": clocks.estimate(start, end),
    }


def build(root):
    grouped = defaultdict(list)
    for name in TEMPLATES:
        with gzip.open(HERE.parent / "release" / f"mi300x-{name}.json.gz", "rt") as f:
            for series in json.load(f)["series"]:
                if series["benchmark"] == "cache_latency":
                    series["benchmark"] = series["sample"] = "pointer_chasing_scalar"
                grouped[series["benchmark"]].append(series)
    output = []
    resources = {}
    for benchmark, group in sorted(grouped.items()):
        tier = {"micro": 1, "full": 2}[group[0]["kind"]]
        plan, runs = collection(root / benchmark / "collection", benchmark, tier)
        clocks = Clocks.read(root / "clock_samples" / benchmark)
        seen = set()
        measured = {}
        for series in group:
            cases = []
            for old in series["cases"]:
                cid = plan[config_key({**series, "x": old["x"]})]
                if cid in seen:
                    raise ValueError(f"duplicate selection for {benchmark} {cid}")
                seen.add(cid)
                cases.append(reduce_case(benchmark, old, cid, runs[cid], clocks, measured))
            fields = ("kind", "benchmark", "sample", "axis", "parameters")
            output.append({**{k: series[k] for k in fields}, "cases": cases})
        resources[benchmark] = measured
    return {
        "gpu": "MI355X", "target": "gfx950", "benchmark_revision": REVISION, "rocm": "7.2.4",
        "timer": "rocprofv3 --kernel-trace", "cpu_verification": "off", "vector_add_warmup": True,
        "clock_policy": "unclamped", "normalization_mhz": TARGET_MHZ,
        "resource_columns": RESOURCES, "trace_resources": resources, "series": output,
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("collection_root", type=Path)
    parser.add_argument("--output", type=Path, default=HERE / "reference.json.gz")
    args = parser.parse_args()
    data = json.dumps(build(args.collection_root), separators=(",", ":"), allow_nan=False).encode()
    args.output.write_bytes(gzip.compress(data, compresslevel=9, mtime=0))
