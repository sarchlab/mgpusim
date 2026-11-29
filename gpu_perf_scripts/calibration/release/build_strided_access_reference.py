"""Build one strided_access series per mode, swizzle pair, wave count, stride and policy."""

import argparse
import csv
import hashlib
from itertools import product
from pathlib import Path

from build_reference import write

WAVES = (1, 2, 4, 8, 16)
STRIDES = (0, *range(4, 257, 4), 1024, 2048, 4096, 16384, 524288)
READS = (1, 8, 64, 512)
POLICIES = ("T", "NT")
TARGET = "26173dd59c1b57eb959e55240aa7392ea26c07ed"
HARDWARE = "MI300X VF kernel time (median, supplementary collection)"


def build(rows, mode):
    flags = [("off", "off")] if mode == "global" else list(product(("off", "on"), repeat=2))
    cells = {}
    for row in rows:
        cache, address = ("off", "off") if mode == "global" else (row["cache_swizzle"], row["address_swizzle"])
        key = (cache, address, int(row["num_waves"]), int(row["lane_stride_bytes"]),
               row["cache_policy"], int(row["reads_per_lane"]))
        limits = tuple(int(row[field]) for field in ("min_ns", "median_ns", "max_ns"))
        if not 0 < limits[0] <= limits[1] <= limits[2] or key in cells:
            raise ValueError(f"Repeated cell or invalid timing at {key}")
        repetitions = int(row["repetitions"])
        if repetitions != (3 if mode == "global" else 7):
            raise ValueError(f"Unexpected repetitions at {key}")
        cells[key] = limits[1], repetitions

    series = []
    case_id = 400_001 if mode == "global" else 402_801
    kernel = "byte_load_coalescing" if mode == "global" else "strided_access"
    for (cache, address), waves, stride, policy in product(flags, WAVES, STRIDES, POLICIES):
        fixed = dict(load_mode=mode, cache_swizzle=cache, address_swizzle=address,
                     num_waves=waves, lane_stride_bytes=stride, cache_policy=policy)
        cases = []
        for reads in READS:
            key = (cache, address, waves, stride, policy, reads)
            if key not in cells:
                raise ValueError(f"Missing measured cell {key}")
            ns, repetitions = cells.pop(key)
            params = {**fixed, "reads_per_lane": reads}
            args = [f"-{k.replace('_', '-')}={v}" for k, v in params.items()]
            cases.append(dict(case=case_id, x=reads, args=args, repetitions=repetitions,
                              launches=[[kernel, waves * 64, 1, 1, waves * 64, 1, 1, ns]]))
            case_id += 1
        series.append(dict(benchmark="strided_access", sample="strided_access", axis="reads_per_lane",
                           parameters=fixed, hardware=HARDWARE, cases=cases))
    if cells:
        raise ValueError(f"Unexpected measured cells: {list(cells)[:3]}")
    return series


def source(path):
    return dict(name=path.name, sha256=hashlib.sha256(path.read_bytes()).hexdigest())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("global_timings", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--buffer-timings", type=Path)
    parser.add_argument("--buffer-archive-sha256")
    args = parser.parse_args()
    if bool(args.buffer_timings) != bool(args.buffer_archive_sha256):
        parser.error("buffer timings and archived evidence digest must be supplied together")
    global_source = dict(
        revision="12fd9ed055594b42aaa7735247c09088b50f9617",
        source_archive_sha256="d6d74da8cec30c59e2072e6599419865dddbc77f2c861775f1c0ac79c7ce77bc",
        raw_archive_sha256="bb928a5228ee5d6a639729eaa2c26b4ec2af8538c744ac9c440de013c1807b5a",
        timings=source(args.global_timings),
        kernel="byte_load_coalescing", simulator_kernel="strided_access",
        measured_hsaco_sha256={"T": "98263920dc047789c07738c64358aa31ab2f962d8557a4fd569dd38d19186566",
                               "NT": "7a58371b64c7cf7040f6cd973fbfbe1a1e7ff4bc85220d0d3fc69aa9d7d0b102"},
        identical_text_sha256={"T": "b13f881afb4a8822c36bb126b308d4f9b381b2d1e597588e9a87af3a0e81bf45",
                               "NT": "f3bad24e8d4ba63e648c04491aa6a80249b81b26719a146f1448a0cef68fabdc"},
    )
    with args.global_timings.open() as f:
        series = build(csv.DictReader(f), "global")
    sources = {"global": global_source}
    if args.buffer_timings:
        with args.buffer_timings.open() as f:
            series.extend(build(csv.DictReader(f), "buffer"))
        sources["buffer"] = dict(revision=TARGET, timings=source(args.buffer_timings),
                                 raw_archive_sha256=args.buffer_archive_sha256, kernel="strided_access",
                                 repetitions=7,
                                 measured_hsaco_sha256={
                                     "T": "da884b6d24365a56a95f681ca16097bcb041a744e2487a65a342487dd18fb12d",
                                     "NT": "8fc5a09b527b87eb81aece6bddb84a5473a6c4d3fdc0e4a03993b1eeb27082d5",
                                 })
    write(args.output, dict(benchmark_revision=TARGET, machine="AMD Instinct MI300X VF",
                            rocm_version="10.2.0", core_clock_limit_mhz=1680,
                            timing_source="rocprofv3 --kernel-trace dispatch duration",
                            sources=sources, series=series))


if __name__ == "__main__":
    main()
