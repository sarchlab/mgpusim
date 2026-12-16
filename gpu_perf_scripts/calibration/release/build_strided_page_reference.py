"""Export simulation arguments or build a paired MI300X strided page or tile sweep."""

import argparse
import csv
from hashlib import sha256
import json
from pathlib import Path
import re
from statistics import median

from build_reference import write

# Pin GPU Benchmarks' --plan output. Order determines the case IDs as well
# as the mapping from trace directories to parameter sets.
PLAN_SHA256 = "826183063ef39f908940b0bfb06156e18b818bed66c4266c86ed3846d8f70e43"
TILE_PLAN_SHA256 = "08c406783c5941ebc8cbaecf953ca880da8c38b33d544b50e6decf693a52db62"
FIRST_ID = 630001
TILE_FIRST_ID = 635001
KERNELS = {"strided_read": "strided_access", "strided_write": "strided_store"}
AXES = {"strided_read": "reads_per_lane", "strided_write": "writes_per_lane"}
TILE_SIZES = ("tile_width", "row_stride_bytes", "num_waves", "num_blocks", "rounds")
SIZES = ("lane_stride_bytes", "num_waves", "num_blocks", "rounds", "pages_2mib")
FIELDS = ("benchmark", "sweep", "wave_layout", "cache_policy", *SIZES)
MICRO = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench"


def identity(c):
    if c["sweep"] == "tile":
        return (c["benchmark"], c["sweep"], c["wave_layout"], c["cache_policy"], c["lane_order"],
                *(int(c[k]) for k in TILE_SIZES))
    return tuple(int(c[k]) if k in SIZES else c[k] for k in FIELDS)


def simulation_plan(cases):
    """Consume the hardware collector's plan, in exactly its published order."""
    encoded = json.dumps(cases, sort_keys=True, separators=(",", ":")).encode()
    digest = sha256(encoded).hexdigest()
    if digest not in {PLAN_SHA256, TILE_PLAN_SHA256}:
        raise ValueError("Expected the GPU Benchmarks page or tile plan")
    tile = digest == TILE_PLAN_SHA256
    options = ("tile_width", "row_stride_bytes", "lane_order") if tile else ("lane_stride_bytes",)
    series = {}
    for i, case in enumerate(cases, TILE_FIRST_ID if tile else FIRST_ID):
        name = case["benchmark"]
        axis = AXES[name]
        x = case["rounds"]
        fixed = {k: case[k] for k in ("sweep", "wave_layout", "num_waves", "cache_policy", *options)}
        if name == "strided_read":
            fixed.update(num_blocks=case["num_blocks"], load_mode="global", cache_swizzle="off", address_swizzle="off")
        args = [f"-{k.replace('_', '-')}={v}" for k, v in {**fixed, axis: x}.items()]
        row = series.setdefault((name, tuple(fixed.items())),
                                dict(benchmark=name, sample=name, kind="micro", parameters=fixed, axis=axis, cases=[]))
        point = dict(case=i, x=x, args=args)
        if not tile:
            point["pages_2mib"] = case["pages_2mib"]
        row["cases"].append(point)
    return list(series.values())


def add_measurements(series, cases, samples):
    first = TILE_FIRST_ID if cases[0]["sweep"] == "tile" else FIRST_ID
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
            case = cases[point["case"] - first]
            observations = times[identity(case)]
            if len(observations) != 7:
                raise ValueError(f"Missing measurements for {case}")
            samples_ns = [observations[i] for i in range(1, 8)]
            threads = 64 * case["num_waves"]
            grid = threads * case["num_blocks"]
            launch = [KERNELS[row["benchmark"]], grid, 1, 1, threads, 1, 1, median(samples_ns)]
            point.update(launches=[launch], repetitions=7, measured_ns=samples_ns)


def check_objects(hashes, sweep="page"):
    for bench, kernel in KERNELS.items():
        suffixes = ("_tile.hsaco", "_tile_interleave.hsaco") if sweep == "tile" else (".hsaco", "_nt.hsaco")
        for suffix in suffixes:
            mode = "_page" if sweep == "page" and bench == "strided_read" else ""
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
    if {r["event"] for r in checks} != {"applied", "sample"} or clocks[-1]["event"] != "restored":
        raise ValueError("Incomplete clock log")
    for r in checks:
        if (r["pci"] != meta["pci"] or r["gpu"] != meta["gpu"] or r["requested_mhz"] != 1680
                or set(r["domains"]) != {f"GFX_{i}" for i in range(8)}
                or any(d["MIN_CLK"] != 1680 or d["MAX_CLK"] != 1680 for d in r["domains"].values())):
            raise ValueError("Unexpected GFX limits")
    cases = meta.pop("cases")
    series = simulation_plan(cases)
    check_objects(meta["sha256"], cases[0]["sweep"])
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
