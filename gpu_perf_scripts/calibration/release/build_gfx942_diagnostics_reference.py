"""Import the verified GPU Benchmarks gfx942_diagnostics.py collection."""

import argparse
import csv
from hashlib import sha256
import json
from pathlib import Path
import re
from statistics import median

from build_reference import write

# The case order, sample flags, scaling axes and launch signatures come from
# the native collector. Reject omissions, reordering and incompatible plans.
PLAN_SHA256 = "712819e92aa2c082ae99fa1341db8d1f8983fcebd9c011da188272ab0582e01c"
RETURN_SHA256 = "aca0627e9154198f5103999587755f7dfc2be51fdc3f4e6e267314ca875c806b"
FIRST_CASE = {PLAN_SHA256: 2300001, RETURN_SHA256: 2400001}
OBJECTS = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench/diagnostics"
REFERENCE = Path(__file__).with_name("mi300x-gfx942-diagnostics.json.gz")
RETURN_REFERENCE = Path(__file__).with_name("mi300x-memory-return.json.gz")


def check_plan(plan):
    encoded = json.dumps(plan, sort_keys=True, separators=(",", ":")).encode()
    digest = sha256(encoded).hexdigest()
    if digest not in FIRST_CASE:
        raise ValueError("Expected a complete gfx942 diagnostics or memory return manifest")
    return digest


def check_clocks(text):
    """Check configured limits, independently of instantaneous clock telemetry."""
    domains = {}
    current = None
    for line in text.splitlines():
        heading = re.fullmatch(r"\s*([A-Z_0-9]+):\s*", line)
        if heading:
            current = None
            key = heading[1]
            if key.startswith("GFX"):
                if key in domains:
                    raise ValueError("Duplicate GFX clock domain")
                current = domains[key] = {}
        elif current is not None:
            field = re.fullmatch(r"\s*(MIN_CLK|MAX_CLK):\s*(\d+) MHz\s*", line)
            if field:
                if field[1] in current:
                    raise ValueError("Duplicate GFX clock limit")
                current[field[1]] = int(field[2])
    if domains != {f"GFX_{i}": {"MIN_CLK": 1680, "MAX_CLK": 1680} for i in range(8)}:
        raise ValueError("Expected 1680 MHz minimum and maximum on all eight GFX domains")


def check_versions(text):
    """Identify the dedicated device and toolchain from hipcc, rocprofv3 and rocminfo."""
    fields = {}
    for key, prefix in (("device", "Marketing Name:"), ("hip", "HIP version:"),
                        ("compiler", "AMD clang version "), ("rocprofv3", "version:"),
                        ("rocm", "rocm_version:")):
        matches = [line.strip().removeprefix(prefix).strip() for line in text.splitlines()
                   if line.strip().startswith(prefix) and (key != "device" or "Instinct" in line)]
        if len(matches) != 1 or not matches[0]:
            raise ValueError(f"Expected a single {key} in the capture metadata")
        fields[key] = matches[0]
    if ("MI300X" not in fields["device"] or fields["rocm"] != "10.2.0" or
            not re.search(r"^ *Name: +gfx942 *$", text, re.MULTILINE)):
        raise ValueError("Expected a gfx942 MI300X with ROCm 10.2.0")
    return fields


def collect_series(plan, rows, digests, first_case):
    keyed = {(case["benchmark"], " ".join(case["args"])): case for case in plan}
    durations = {key: {} for key in keyed}
    for row in rows:
        key = row["benchmark"], row["args"]
        case = keyed.get(key)
        rep = int(row["rep"])
        start, end = int(row["start_ns"]), int(row["end_ns"])
        if (case is None or row["kernel"] != case["kernel"] or
                int(row["grid_x"]) != case["grid_x"] or int(row["group_x"]) != case["group_x"] or
                row["sha256"] != digests[case["benchmark"]] or start < 0 or end <= start or
                rep not in range(1, 8) or rep in durations[key]):
            raise ValueError(f"Unexpected dispatch or repetition {rep} for {key}")
        durations[key][rep] = end - start

    series = {}
    for case_id, (key, case) in enumerate(keyed.items(), first_case):
        if len(durations[key]) != 7:
            raise ValueError(f"Missing measurements for {key}")
        params = case["params"].copy()
        x = params.pop(case["axis"])
        name = case["benchmark"]
        group = (name, tuple(sorted(params.items())))
        row = series.setdefault(group, dict(benchmark=name, sample=name, kind="micro",
                                             axis=case["axis"], parameters=params, cases=[]))
        launch = [case["kernel"], case["grid_x"], 1, 1, case["group_x"], 1, 1, median(durations[key].values())]
        row["cases"].append(dict(case=case_id, args=case["args"], x=x, repetitions=7, launches=[launch]))
    return list(series.values())


def build(manifest, dispatches, before, after, versions, revision):
    if not re.fullmatch("[0-9a-f]{40}", revision):
        raise ValueError("Expected full GPU Benchmarks git commit")
    plan = json.loads(manifest.read_text())
    manifest_hash = check_plan(plan)
    check_clocks(before.read_text())
    check_clocks(after.read_text())
    platform = check_versions(versions.read_text())
    names = sorted({case["benchmark"] for case in plan})
    digests = {name: sha256((OBJECTS / f"{name}.hsaco").read_bytes()).hexdigest() for name in names}
    with dispatches.open(newline="") as stream:
        series = collect_series(plan, csv.DictReader(stream), digests, FIRST_CASE[manifest_hash])
    hashes = {name: sha256(path.read_bytes()).hexdigest() for name, path in
              (("dispatches", dispatches), ("clocks_before", before), ("clocks_after", after),
               ("versions", versions))}
    return dict(platform=platform, benchmark_revision=revision, manifest_sha256=manifest_hash, sources_sha256=hashes,
                hsaco_sha256=digests, vector_add_warmup=True, gfx_clock_min_mhz=1680, gfx_clock_max_mhz=1680,
                timer="Median of seven verified rocprofv3 --kernel-trace dispatch durations (ns)", series=series)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--manifest", required=True, type=Path)
    parser.add_argument("--dispatches", required=True, type=Path, help="Collector results.csv")
    parser.add_argument("--clocks-before", required=True, type=Path, help="amd-smi metric --clock text")
    parser.add_argument("--clocks-after", required=True, type=Path, help="amd-smi metric --clock text")
    parser.add_argument("--versions", required=True, type=Path, help="hipcc, rocprofv3 and rocminfo output")
    parser.add_argument("--revision", required=True, help="GPU Benchmarks source commit")
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    write(args.output, build(args.manifest, args.dispatches, args.clocks_before, args.clocks_after, args.versions, args.revision))


if __name__ == "__main__":
    main()
