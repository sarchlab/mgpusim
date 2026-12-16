"""Generate the dispatch template and validate the returned ROCm measurements."""

import argparse
import gzip
import hashlib
import itertools
import json
import re
from pathlib import Path

from build_reference import write

SAMPLE = "instruction_sequence"
PAIRS = ("valu_valu", "valu_salu", "valu_branch", "salu_valu", "salu_branch",
         "valu_vmem", "valu_lds", "firstlane")
GAPS = (0, 1, 2, 3, 4, 8, 16, 64)
ITERATIONS = (1024, 4096, 16384)
OBJECT = Path(__file__).resolve().parents[3] / "amd/benchmarks/microbench/loopkernels/sequence.hsaco"


def template():
    series = []
    for pair, mode, gap, waves in itertools.product(PAIRS, ("dependent", "independent"), GAPS, (1, 4, 16)):
        params = {"pattern": "dependency_chain", "instruction_pair": pair, "dependency": mode,
                  "instruction_gap": gap, "num_waves": waves, "num_blocks": 1}
        threads = waves * 64
        launch = [f"seq_{pair}_{mode}_g{gap}", threads, 1, 1, threads, 1, 1, None]
        cases = []
        for x in ITERATIONS:
            args = [f"-{k.replace('_', '-')}={v}" for k, v in params.items()] + [f"-iterations={x}"]
            cases.append({"case": 3000000 + len(series) * len(ITERATIONS) + len(cases),
                          "x": x, "args": args, "launches": [launch.copy()]})
        series.append({"benchmark": SAMPLE, "sample": SAMPLE, "kind": "micro", "axis": "iterations",
                       "parameters": params, "cases": cases})
    return {"vector_add_warmup": True, "series": series}


def check_clocks(records):
    required = {f"GFX_{i}" for i in range(8)}
    events = set()
    for row in records:
        if "MI300X" not in row["gpu"].upper() or row["requested_mhz"] != 1680:
            raise ValueError("Expected MI300X at 1680 MHz")
        if row["event"] in ("applied", "sample", "before_restore"):
            events.add(row["event"])
            if set(row["domains"]) != required or any(
                    d["MIN_CLK"] != 1680 or d["MAX_CLK"] != 1680 for d in row["domains"].values()):
                raise ValueError("Clock readback must confirm 1680 MHz on all eight XCDs")
    if not {"applied", "before_restore"} <= events:
        raise ValueError("Missing clock readback")


def build(data):
    if (data["schema_version"] != 1 or data["cpu_verification"] != "on" or data["repetitions"] != 7
            or data["timer"] != "rocprofv3 --kernel-trace" or data["rejected_cases"] or data["incomplete_cases"]
            or not re.fullmatch("[a-f0-9]{40}", data["benchmark_revision"])):
        raise ValueError("Expected complete verified seven-repeat kernel traces")
    result = template()
    for series, expected in zip(data["series"], result["series"], strict=True):
        if any(series[key] != value for key, value in expected.items() if key != "cases"):
            raise ValueError("Unexpected series metadata")
        for case, target in zip(series["cases"], expected["cases"], strict=True):
            launch, = case["launches"]
            time = launch[-1]
            if (case["repetitions"] != 7 or case["vector_add_warmup"] is not True or
                    type(time) is not int or time <= 0):
                raise ValueError("Invalid duration, repetition count or warmer")
            target["launches"][0][-1] = time
            if any(case[key] != value for key, value in target.items()):
                raise ValueError("Unexpected dispatch or sample arguments")
            target["repetitions"] = 7
    result.update(benchmark_revision=data["benchmark_revision"], gfx_clock_min_mhz=1680,
                  gfx_clock_max_mhz=1680, timer="Median of seven verified rocprofv3 kernel traces")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--template", action="store_true", help="Emit unmeasured signatures for export_dispatch_reference.py")
    mode.add_argument("--export", type=Path, help="GPU Benchmarks export_dispatch_reference.py output")
    parser.add_argument("--clocks", type=Path)
    parser.add_argument("--hsaco", type=Path, help="Native sequence.hsaco used during collection")
    args = parser.parse_args()
    if args.template:
        write(args.output, template())
        return
    if not args.clocks or not args.hsaco:
        parser.error("Supply --clocks and --hsaco with --export")
    if args.hsaco.read_bytes() != OBJECT.read_bytes():
        raise ValueError("Native and embedded code objects differ")
    check_clocks(map(json.loads, args.clocks.read_text().splitlines()))
    with gzip.open(args.export, "rt") as stream:
        result = build(json.load(stream))
    result["sources_sha256"] = {path.name: hashlib.sha256(path.read_bytes()).hexdigest()
                                for path in (args.export, args.clocks, args.hsaco)}
    write(args.output, result)


if __name__ == "__main__":
    main()
