"""Import the complete MI300X block_handoff sweep, keeping the two dispatches separate."""
import argparse
import csv
import gzip
from hashlib import sha256
from itertools import product
import json
from pathlib import Path
from statistics import median

from build_reference import write
from build_xcd_line_handoff_reference import BENCHMARK, REPETITIONS, ROLES

ROOT = Path(__file__).resolve().parent
OBJECT = ROOT.parents[2] / "amd/benchmarks/microbench/xcdlinehandoff/xcd_block_handoff.hsaco"
DISPATCHES = ROOT / "mi300x-xcd-block-handoff-dispatches.csv.gz"
REFERENCE = ROOT / "mi300x-xcd-block-handoff.json.gz"
SIZES = tuple(mib*1024 for mib in (
    2, 4, 6, 8, 10, 12, 16, 20, 24, 28, 32, 40, 48, 64, 96, 128, 160, 192, 224, 256, 320, 384))
PLACEMENTS = (("same", 0), ("same", 1), ("same", 2), ("same", 4), ("same", 8), ("other", 0))
SERIES = tuple(product(("write", "read_write"), ("read", "write", "read_write"), PLACEMENTS, (4096, 8192)))


def build(rows):
    measured = {}
    for row in rows:
        width, size = int(row["bytes_per_wave"]), int(row["payload_kib"])
        series = (row["producer_op"], row["consumer_op"], (row["consumer_buffer"], int(row["rotation"])), width)
        rep, role = int(row["repetition"]), row["kernel"]
        key = series, size, rep, role
        if (row["pattern"] != "block_handoff" or series not in SERIES or size not in SIZES
                or rep not in REPETITIONS or role not in ROLES or key in measured):
            raise ValueError(f"unexpected or duplicate block handoff dispatch {key}")
        start, end = int(row["start_ns"]), int(row["end_ns"])
        if (row["kernel_symbol"] != f"xcd_block_{role}_{row[role + '_op']}"
                or not 0 < start < end or int(row["duration_ns"]) != end-start
                or int(row["num_blocks"]) != size*1024//width or int(row["threads_per_block"]) != 64):
            raise ValueError(f"invalid block handoff dispatch {key}")
        measured[key] = (start, end, int(row["dispatch_id"]), row["agent_id"], row["queue_id"], row["raw_dir"])

    output = []
    sources = set()
    for series in SERIES:
        producer, consumer, (buffer, rotation), width = series
        params = dict(pattern="block_handoff", producer_op=producer, consumer_op=consumer,
                      consumer_buffer=buffer, rotation=rotation, bytes_per_wave=width)
        cases = []
        for size in SIZES:
            samples = {role: [] for role in ROLES}
            for rep in REPETITIONS:
                try:
                    first, second = [measured[series, size, rep, role] for role in ROLES]
                except KeyError as exc:
                    raise ValueError(f"missing dispatch {exc}") from exc
                if (first[1] > second[0] or first[2] >= second[2] or first[3:] != second[3:]
                        or not all(first[3:]) or first[-1] in sources):
                    raise ValueError(f"unpaired or reused source for {series} at {size}, repetition {rep}")
                sources.add(first[-1])
                for role, pair in zip(ROLES, (first, second)):
                    samples[role].append(pair[1]-pair[0])
            grid = size*1024//width*64
            launches = [[f"xcd_block_{role}_{params[role + '_op']}", grid, 1, 1, 64, 1, 1, median(samples[role])]
                        for role in ROLES]
            flags = dict(params, payload_kib=size)
            args = [f"-{k.replace('_', '-')}={v}" for k, v in flags.items()]
            cases.append(dict(case=1_510_001 + len(output)*len(SIZES) + len(cases),
                              x=size, args=args, repetitions=7, launches=launches))
        output.append(dict(benchmark=BENCHMARK, kind="micro", sample=BENCHMARK, axis="payload_kib",
                           parameters=params, cases=cases))
    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("collection", type=Path, help="directory from collect_block_handoff.py")
    parser.add_argument("--benchmark-revision", required=True)
    parser.add_argument("--rocm-version", required=True)
    args = parser.parse_args()
    metadata = json.loads((args.collection / "metadata.json").read_text())
    digest = sha256(OBJECT.read_bytes()).hexdigest()
    if (metadata["diagnostic"] or metadata["clock_mhz"] != 1680 or "MI300X" not in metadata["gpu"].upper()
            or metadata["object_sha256"] != digest):
        raise ValueError("expected MI300X timed object at 1680 MHz matching the embedded HSACO")
    clocks = [json.loads(line) for line in (args.collection / "clocks.jsonl").read_text().splitlines()]
    samples = [r for r in clocks if r["event"] in ("sample", "applied")]
    if (not samples or clocks[-1]["event"] != "restored" or any(
            r["pci"] != metadata["pci"] or set(r["domains"]) != {f"GFX_{i}" for i in range(8)}
            or any(d["MIN_CLK"] != 1680 or d["MAX_CLK"] != 1680 for d in r["domains"].values())
            for r in samples)):
        raise ValueError("expected clock readback from all eight XCDs and restoration")
    raw = (args.collection / "dispatches.csv").read_bytes()
    series = build(csv.DictReader(raw.decode().splitlines()))
    DISPATCHES.write_bytes(gzip.compress(raw, mtime=0))
    write(REFERENCE, dict(benchmark_revision=args.benchmark_revision, object_sha256=digest,
                          rocm_version=args.rocm_version, machine=metadata["gpu"], vector_add_warmup=True,
                          configured_gfx_clock_mhz=1680, collection_finished_at=clocks[-1]["utc"],
                          timing_source="rocprofv3 --kernel-trace, median of seven warmed dispatches",
                          raw_input=dict(name=DISPATCHES.name, sha256=sha256(DISPATCHES.read_bytes()).hexdigest()),
                          series=series))


if __name__ == "__main__":
    main()
