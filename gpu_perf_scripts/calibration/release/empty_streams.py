"""Fixed-stream MI300X Empty Kernel reference and per-case wave-clock replay."""

import base64
import gzip
import hashlib
import json
import re
import sqlite3
from contextlib import closing
from typing import NamedTuple

from build_empty_kernel_relaunch_reference import (
    BLOCK_SIZES, GRID_SIZES, CONFIGURATIONS, SEQUENCE_CONFIGURATIONS,
)

FORMAT = "mi300x-empty-streams-v1"
STREAMS = (2, 4)
# With a wait after each launch, larger grids repeat the result of this one.
LARGEST_WITH_WAIT = 32_768
SINGLE_GRIDS = [*GRID_SIZES, 500000, 1000000, 2097152]
SYMBOL = {"A": "_Z12empty_kernelv", "B": "empty_kernel_b"}
NAMES = {"_Z12empty_kernelv": "empty_kernel()", "empty_kernel_b": "empty_kernel_b"}
ABI = "wave-clock-v1"
ARCH = "gfx942"


class Config(NamedTuple):
    num_blocks: int
    block_size: int
    stream_index: int
    sync_mode: str = "each"
    launch_count: int = 1
    launch_sequence: str = ""
    fence_scope: str = ""

    def sequence(self):
        return self.launch_sequence or "A" * self.launch_count

    def fixed(self):
        fixed = dict(block_size=self.block_size, stream_index=self.stream_index, sync_mode=self.sync_mode)
        if self.launch_sequence:
            fixed.update(launch_sequence=self.launch_sequence, fence_scope=self.fence_scope)
        else:
            fixed["launch_count"] = self.launch_count
        return fixed


def catalog():
    # The first 374 entries follow the collector's one-based standalone plan.
    for n in SINGLE_GRIDS:
        for size in BLOCK_SIZES:
            for q in STREAMS:
                yield Config(n, size, q)
    for n, size, mode in CONFIGURATIONS:
        for q in STREAMS:
            yield Config(n, size, q, mode, 3)
    for n, size, mode, seq, scope in SEQUENCE_CONFIGURATIONS:
        for q in STREAMS:
            yield Config(n, size, q, mode, 3, seq, scope)


def valid_ns(value):
    return type(value) is int and value > 0 and value % 10 == 0


def manifest(config, images):
    launches = []
    for token in config.sequence():
        symbol = SYMBOL[token]
        image = images[symbol]
        launches.append(dict(kernel_symbol=symbol, source_sha256=image["source_sha256"],
                             object_sha256=image["sha256"], private_segment_size=0, group_segment_size=0,
                             grid=[config.num_blocks * config.block_size, 1, 1],
                             workgroup=[config.block_size, 1, 1], kernarg_storage="gpu-coarse",
                             wave_log_storage="gpu-coarse"))
    return launches


def series(data, *, allow_pilot):
    if (data["gpu"] != "MI300X" or data["repetitions"] != 5 or data["vector_add_warmup"] is not False
            or (data["pilot"] is not False and not (allow_pilot and data["pilot"] is True))):
        raise ValueError("Expected a complete MI300X wave-clock reference")
    medians = {}
    for row in data["measurements"]:
        cfg = Config(**row["config"])
        ns = row["duration_ns"]
        if cfg in medians or len(ns) != len(cfg.sequence()) or not all(map(valid_ns, ns)):
            raise ValueError(f"Duplicate configuration or invalid clock span for {cfg}")
        medians[cfg] = ns
    expected = list(catalog())
    if not medians or not medians.keys() <= set(expected) or (not data["pilot"] and len(medians) != len(expected)):
        raise ValueError("Incomplete or unexpected Empty Kernel grid")
    groups = {}
    for number, cfg in enumerate(expected, 5_100_001):
        if cfg not in medians:
            continue
        if any(cfg._replace(stream_index=q) not in medians for q in STREAMS):
            raise ValueError(f"Missing paired stream for {cfg}")
        if cfg.sync_mode == "each" and cfg.num_blocks > LARGEST_WITH_WAIT:
            continue
        fixed = cfg.fixed()
        group = groups.setdefault(cfg[1:], dict(benchmark="empty_kernel", sample="empty_kernel", kind="micro",
                                               axis="num_blocks", parameters=fixed, kernel_symbols=NAMES, cases=[]))
        args = [f"-num-blocks={cfg.num_blocks}", *(f"-{k.replace('_','-')}={v}" for k, v in fixed.items())]
        entries = manifest(cfg, data["images"])
        rows = [[NAMES[m["kernel_symbol"]], *m["grid"], *m["workgroup"], ns]
                for m, ns in zip(entries, medians[cfg], strict=True)]
        objects = {SYMBOL[t]: data["images"][SYMBOL[t]] for t in cfg.sequence()}
        group["cases"].append(dict(case=number, x=cfg.num_blocks, args=args, repetitions=5,
                                   vector_add_warmup=False, launches=rows,
                                   wave_clock=dict(launches=entries, images=objects)))
    return list(groups.values())


def prepare(clock, directory):
    # The two small instrumented ELFs travel with the case so prebuilt workers
    # need neither a hardware archive mount nor a new download step.
    for image in clock["images"].values():
        for name, encoded in image["files"].items():
            if not re.fullmatch(r"[0-9a-f]{64}(?:\.(?:hsaco|json)|-[0-9]+-[0-9a-f]{64}\.idx)", name):
                raise ValueError("Bad wave-clock artifact name")
            raw = gzip.decompress(base64.b64decode(encoded, validate=True))
            if name.endswith(".hsaco") and hashlib.sha256(raw).hexdigest() != image["sha256"]:
                raise ValueError("Clocked ELF SHA-256 mismatch")
            (directory / name).write_bytes(raw)
    path = directory / "replay.json"
    path.write_text(json.dumps(dict(arch=ARCH, abi=ABI, objects=".", launches=clock["launches"])))
    return f"-wave-clock={path.resolve()}"


def results(clock, directory):
    """Accept only a complete set of verified, instrumented dispatches."""
    uri = (directory / "timing.sqlite3").resolve().as_uri() + "?mode=ro"
    with closing(sqlite3.connect(uri, uri=True)) as db:
        trace = db.execute("""
            SELECT LaunchID, ABI, Arch, Kernel, SourceSHA256, ObjectSHA256,
                   KernargStorage, WaveLogStorage, GridX, GridY, GridZ, GroupX, GroupY, GroupZ,
                   PrivateSegmentSize, GroupSegmentSize, BeginTick, EndTick, DurationNS
            FROM "mgpusim$kernel_wave_spans" ORDER BY LaunchID
        """).fetchall()
    if not trace or len(trace) != len(clock["launches"]):
        raise ValueError("Wrong clocked launch count")
    rows = []
    for i, (entry, actual) in enumerate(zip(clock["launches"], trace, strict=True), 1):
        identity = (i, ABI, ARCH, entry["kernel_symbol"], entry["source_sha256"], entry["object_sha256"],
                    entry["kernarg_storage"], entry["wave_log_storage"], *entry["grid"], *entry["workgroup"],
                    entry["private_segment_size"], entry["group_segment_size"])
        begin, end, ns = actual[-3:]
        if (actual[:-3] != identity or any(type(v) is not int for v in (actual[0], *actual[8:]))
                or not 0 < begin < end <= (2**64 - 1) // 10 or ns != 10 * (end - begin)):
            raise ValueError(f"Unexpected clocked launch or duration at position {i}")
        rows.append([entry["kernel_symbol"], *entry["grid"], *entry["workgroup"], ns])
    return dict(status="complete", launches=rows, timer=ABI)
