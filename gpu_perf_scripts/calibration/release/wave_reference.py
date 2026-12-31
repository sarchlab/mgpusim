"""Load only the measured wave-clock identities and images needed by a case."""
from functools import lru_cache
import gzip
import hashlib
import json
import mmap
import os
import re
from zipfile import BadZipFile, ZipFile
from collections import defaultdict
from pathlib import Path

import empty_streams

HERE = Path(__file__).resolve().parent
MANIFESTS = HERE / "mi300x-wave-manifests.json.gz"
IMAGES = HERE / "mi300x-wave-images.zip"
FILES = (MANIFESTS, IMAGES)


@lru_cache(maxsize=1)
def _index():
    # 950,573 timed positions share just over 12,000 dispatch shapes.
    with gzip.open(MANIFESTS) as f:
        data = json.load(f)
    shapes = [dict(data["symbols"][symbol], grid=g[:3], workgroup=g[3:])
              for symbol, *g in data["shapes"]]
    return shapes, data["manifests"]


def manifest(clock):
    if "manifest" not in clock:  # Standalone fixed-stream reference.
        return clock["launches"]
    shapes, orders = _index()
    key = clock["manifest"]
    if type(key) is not int or not 0 <= key < len(orders):
        raise ValueError("Unknown dispatch manifest")
    return [shapes[i] for i in orders[key]]


def matches(clock, rows):
    """Recheck worker results at ingestion, including every untimed primer."""
    launches = manifest(clock)
    return len(rows) == len(launches) and all(
        row[:-1] == [entry["kernel_symbol"], *entry["grid"], *entry["workgroup"]]
        and empty_streams.valid_ns(row[-1]) for row, entry in zip(rows, launches)
    )


@lru_cache(maxsize=1)
def digest():
    # Include replay materials in pool identity even when their IDs stay put.
    h = hashlib.sha256()
    for p in FILES:
        h.update(hashlib.sha256(p.read_bytes()).digest())
    return h.hexdigest()


def xor_bytes(left, right):
    return (int.from_bytes(left, "little") ^ int.from_bytes(right, "little")).to_bytes(len(left), "little")


def reconstruct(source, offsets, delta, expected):
    """Input is already authenticated. Restore aligned spans, then verify the complete ELF."""
    raw = bytearray()
    for start, length in offsets:
        if start < 0 or length <= 0 or len(raw)+length > len(delta):
            raise ValueError("Invalid image offset")
        raw.extend(source[start:start+length].ljust(length, b"\0"))
    if len(raw) != len(delta):
        raise ValueError("Incomplete image delta")
    result = xor_bytes(delta, raw)
    if hashlib.sha256(result).hexdigest() != expected:
        raise ValueError("Clocked ELF SHA-256 mismatch")
    return result


def embedded_files():
    """The prebuilt archive must also carry the bases used for its deltas."""
    with ZipFile(IMAGES) as archive:
        index = json.loads(archive.read("sources.json"))
    return sorted({e["path"] for e in index.values() if "path" in e})


def original_path(source, env):
    if "path" in source:
        return HERE.parents[2]/source["path"]
    name = source["sha256"]+".co"
    for key, value in env.items():
        if key in {"TIER4_CATALOG", "TIER5_BUNDLE"}:
            candidate = Path(value)/"images"/name
        elif key in {"ROCFFT_CATALOG", "ROCBLAS_CATALOG", "ROCPRIM_CATALOG",
                     "ROCSPARSE_CATALOG", "MIOPEN_CATALOG", "HIPBLASLT_CATALOG"}:
            candidate = Path(value)/name
        elif key.startswith("AITER_") and key.endswith("_HSACO"):
            candidate = Path(value)
            if not candidate.is_file() or hashlib.sha256(candidate.read_bytes()).hexdigest() != source["sha256"]:
                continue
        else:
            continue
        if candidate.is_file():
            return candidate
    raise ValueError(f"Missing pinned source {name}")


def _write_image(archive, root, source, raw, digest):
    entry = json.loads(archive.read(digest+".json"))
    meta = entry["metadata"]
    if (meta["source_sha256"] != source or meta["sha256"] != digest or
            type(meta["descriptor"]) is not int or not re.fullmatch("[a-f0-9]{64}", meta["generator"])):
        raise ValueError("Mismatched image identity")
    image = reconstruct(raw, entry["offsets"], archive.read(digest+".delta"), digest)
    (root/(digest+".hsaco")).write_bytes(image)
    (root/(digest+".json")).write_text(json.dumps(meta))
    key = "{source_sha256}-{descriptor}-{generator}.idx".format(**meta)
    (root/key).write_text(entry["index"]+"\n")


def prepare(clock, directory, env):
    """Materialize one case, without expanding other workloads or shipping ELFs in the task."""
    launches = manifest(clock)
    env = dict(os.environ if env is None else env)
    env.pop("MGPUSIM_CLOCK_BINDINGS", None)
    selected, bindings = defaultdict(set), {}
    for item in launches:
        selected[item["source_sha256"]].add(item["object_sha256"])
    try:
        with ZipFile(IMAGES) as archive:
            index = json.loads(archive.read("sources.json"))
            for sha, digests in selected.items():
                entry = index[sha]
                path = original_path(entry, env)
                with path.open("rb") as f, mmap.mmap(f.fileno(), 0, access=mmap.ACCESS_READ) as pinned:
                    if hashlib.sha256(pinned).hexdigest() != entry["sha256"]:
                        raise ValueError(f"Wrong pinned source SHA-256 for {sha}")
                    raw = pinned
                    if entry["sha256"] != sha:
                        raw = reconstruct(pinned, entry["offsets"], archive.read(sha+".source"), sha)
                        (directory/(sha+".co")).write_bytes(raw)
                        bindings[entry["sha256"]] = sha
                    for digest in digests:
                        _write_image(archive, directory, sha, raw, digest)
    except BadZipFile as exc:
        raise ValueError("Damaged image archive") from exc
    if bindings:
        path = directory/"sources.json"
        path.write_text(json.dumps(bindings))
        env["MGPUSIM_CLOCK_BINDINGS"] = str(path.resolve())
    return dict(launches=launches, images={}), env
