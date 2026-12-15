"""Export simulation arguments or build a paired MI300X strided page sweep."""

import argparse
import csv
from hashlib import sha256
import json
from pathlib import Path
import re
from statistics import median

from build_reference import write

KERNELS = {"strided_read": "strided_access", "strided_write": "strided_store"}
AXES = {"strided_read": "reads_per_lane", "strided_write": "writes_per_lane"}
SIZES = ("lane_stride_bytes", "num_waves", "num_blocks", "rounds", "pages_2mib")
FIELDS = ("benchmark", "sweep", "wave_layout", "cache_policy", *SIZES)
MICRO = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench"


def identity(c):
    return tuple(int(c[k]) if k in SIZES else c[k] for k in FIELDS)


def simulation_plan(cases):
    """Consume the hardware collector's plan, in exactly its published order."""
    keys = {identity(c) for c in cases}
    if len(cases) != 264 or len(keys) != 264 or sum(c["benchmark"] == "strided_read" for c in cases) != 138:
        raise ValueError("Expected 138 read and 126 write configurations")
    series = {}
    for i, case in enumerate(cases, 630001):
        name = case["benchmark"]
        axis = AXES[name]
        stride, waves, groups, x, pages = (case[k] for k in SIZES)
        pitch = (63 * stride + 4 + 127) // 128 * 128
        accessed = {(w * pitch + lane * stride) >> 21 for w in range(waves) for lane in range(64)}
        if (case["sweep"] != "page" or case["wave_layout"] != "private" or
                case["cache_policy"] not in ("T", "NT") or pages != len(accessed) or
                (name == "strided_write" and groups != 1)):
            raise ValueError(f"Invalid page layout {case}")
        fixed = dict(sweep="page", wave_layout="private", num_waves=waves,
                     cache_policy=case["cache_policy"], lane_stride_bytes=stride)
        if name == "strided_read":
            fixed.update(num_blocks=groups, load_mode="global", cache_swizzle="off", address_swizzle="off")
        args = [f"-{k.replace('_', '-')}={v}" for k, v in {**fixed, axis: x}.items()]
        row = series.setdefault((name, tuple(fixed.items())),
                                dict(benchmark=name, sample=name, kind="micro", parameters=fixed, axis=axis, cases=[]))
        row["cases"].append(dict(case=i, x=x, args=args, pages_2mib=pages))
    for row in series.values():
        if [p["x"] for p in row["cases"]] != [64, 512]:
            raise ValueError(f"Incomplete series {row['parameters']}")
    return list(series.values())


def add_measurements(series, cases, samples):
    times = {identity(c): {} for c in cases}
    for r in samples:
        key = identity(r)
        rep = int(r["rep"])
        duration = int(r["end_ns"]) - int(r["start_ns"])
        threads = int(r["num_waves"]) * 64
        if (key not in times or rep in times[key] or rep not in range(1, 8) or duration <= 0 or
                r["kernel"] != KERNELS[r["benchmark"]] or int(r["block_x"]) != threads or
                int(r["grid_x"]) != threads * int(r["num_blocks"])):
            raise ValueError(f"Unexpected dispatch {r}")
        times[key][rep] = duration
    for row in series:
        for point in row["cases"]:
            case = cases[point["case"] - 630001]
            observations = times[identity(case)]
            if len(observations) != 7:
                raise ValueError(f"Missing measurements for {case}")
            samples_ns = [observations[i] for i in range(1, 8)]
            threads = 64 * case["num_waves"]
            grid = threads * case["num_blocks"]
            launch = [KERNELS[row["benchmark"]], grid, 1, 1, threads, 1, 1, median(samples_ns)]
            point.update(launches=[launch], repetitions=7, measured_ns=samples_ns)


def check_objects(hashes):
    for bench, kernel in KERNELS.items():
        for suffix in (".hsaco", "_nt.hsaco"):
            mode = "_page" if bench == "strided_read" else ""
            path = MICRO / kernel.replace("_", "") / (kernel + mode + suffix)
            if sha256(path.read_bytes()).hexdigest() != hashes[bench + mode + suffix]:
                raise ValueError(f"{path} differs from the measured code object")


def build(folder):
    meta = json.loads((folder / "metadata.json").read_text())
    if ("MI300X" not in meta["gpu"].upper() or meta["clock_mhz"] != 1680 or meta["repetitions"] != 7
            or not re.fullmatch("[0-9a-f]{40}", meta["revision"])):
        raise ValueError("Unexpected collection settings")
    clocks = [json.loads(s) for s in (folder / "clocks.jsonl").read_text().splitlines()]
    checks = [r for r in clocks if r["event"] in {"applied", "sample"}]
    if not checks or clocks[-1]["event"] != "restored":
        raise ValueError("Incomplete clock log")
    for r in checks:
        if (r["pci"] != meta["pci"] or set(r["domains"]) != {f"GFX_{i}" for i in range(8)}
                or any(d["MIN_CLK"] != 1680 or d["MAX_CLK"] != 1680 for d in r["domains"].values())):
            raise ValueError("Unexpected GFX limits")
    check_objects(meta["sha256"])
    cases = meta.pop("cases")
    series = simulation_plan(cases)
    with (folder / "samples.csv").open(newline="") as src:
        add_measurements(series, cases, csv.DictReader(src))
    hashes = {name: sha256((folder / name).read_bytes()).hexdigest()
              for name in ("metadata.json", "samples.csv", "clocks.jsonl")}
    return dict(series=series, provenance=meta, sources_sha256=hashes)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("input", type=Path, help="collection directory or, with --plan, collector plan JSON")
    parser.add_argument("output", type=Path)
    parser.add_argument("--plan", action="store_true", help="only export series arguments (no timing data)")
    args = parser.parse_args()
    if args.plan:
        manifest = simulation_plan(json.loads(args.input.read_text()))
        args.output.write_text(json.dumps({"series": manifest}, indent=2) + "\n")
    else:
        write(args.output, build(args.input))
