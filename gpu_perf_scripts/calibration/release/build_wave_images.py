"""Pack only deltas from checked-in or independently pinned sample images."""
import gzip
import hashlib
import json
import csv
import struct
from collections import defaultdict
from pathlib import Path
from zipfile import ZipFile, ZipInfo, ZIP_DEFLATED

from wave_reference import HERE, IMAGES, MANIFESTS, reconstruct, xor_bytes


def segments(raw):
    ph = struct.unpack_from("<Q", raw, 32)[0]
    count = struct.unpack_from("<H", raw, 56)[0]
    for i in range(count):
        kind, flags, off, addr, _, size = struct.unpack_from("<IIQQQQ", raw, ph+56*i)
        if kind == 1:
            yield flags, off, addr, size


def symbol_size(raw, entry):
    table = struct.unpack_from("<Q", raw, 40)[0]
    count = struct.unpack_from("<H", raw, 60)[0]
    following = []
    for i in range(count):
        _, kind, _, _, offset, size = struct.unpack_from("<IIQQQQ", raw, table+64*i)
        if kind == 11:  # SHT_DYNSYM
            for pos in range(offset, offset+size, 24):
                value, length = struct.unpack_from("<QQ", raw, pos+8)
                if value == entry and length:
                    return length
                if value > entry and raw[pos+4] & 15 == 2:
                    following.append(value)
    # Standalone assembly leaves st_size unset. The collector trims padding
    # after the last s_endpgm before the next function in this segment.
    _, off, va, size = next(s for s in segments(raw) if s[0] & 1)
    start = entry-va+off
    stop = min(va+size, *following) if following else va+size
    end = raw.rfind(bytes.fromhex("000081bf"), start, off + stop - va)
    if end < start:
        raise ValueError("No assembly end instruction")
    return end + 4 - start


def ranges(source, target, meta):
    # Preserve the original code and debug sections as copy ranges. Never
    # include the bytes displaced by the probe pages as literal differences.
    if not meta:
        return [[0, len(target)]]

    def offset(addr):
        return next(off + addr - va for _, off, va, size in segments(source) if va <= addr < va + size)

    descriptor = meta["descriptor"]
    entry = descriptor + struct.unpack_from("<q", source, offset(descriptor)+16)[0]
    code = offset(entry)
    preload = meta["preload_bytes"]
    text, length = next((off, size) for flags, off, _, size in segments(source) if flags & 1)
    dest, size = next((off, size) for flags, off, _, size in segments(target) if flags & 1)
    zero = len(source)
    if len(target) == len(source)+8192:
        # The collector inserts a 256-byte entry probe after the optional
        # preload, and an exit stub after long kernels. Both pages are 4 KiB.
        tail = size-length-256
        bias = dest - text - 3840
        if bias not in (0, 256) or tail not in (0, 256):
            raise ValueError(f"Unsupported probe layout {text} {dest} {size} {length} {meta['kernel']}")
        end = code+symbol_size(source, entry) if tail else text+length
        items = [[0, text], [zero, 3840+bias], [text, code+preload-text], [zero, 256],
                 [code+preload, end-code-preload], [zero, tail], [end, text+length-end],
                 [zero, 4096-tail-bias], [text+length, len(source)-text-length]]
    else:
        # Standalone Tensile entries retain the selected body from a large
        # shared library. Only metadata, probes and exit branches change.
        body = symbol_size(source, entry)
        probe = min((256, 512), key=lambda n: sum(
            x != y for x, y in zip(source[code+preload:code+body], target[dest+preload+n:dest+body+n])))
        items = [[0, dest], [code, preload], [zero, probe], [code+preload, body-preload],
                 [zero, len(target)-dest-body-probe]]
    return [run for run in items if run[1]]


def difference(source, target, metadata, digest):
    runs = ranges(source, target, metadata)
    base = b"".join(source[start:start+n].ljust(n, b"\0") for start, n in runs)
    delta = xor_bytes(target, base)
    reconstruct(source, runs, delta, digest)
    return runs, delta


def save(archive, name, data):
    member = ZipInfo(name)  # stable timestamps, no host paths
    member.create_system = 3
    archive.writestr(member, data, compress_type=ZIP_DEFLATED, compresslevel=6)


def build(files, sources, objects):
    with (HERE/"mi300x-wave-bindings.csv").open() as stream:
        overrides = {r["measured_sha256"]: {k: r[k] for k in ("sha256", "path") if r[k]}
                     for r in csv.DictReader(stream)}
    repo = HERE.parents[2]
    native = {hashlib.sha256(p.read_bytes()).hexdigest(): p.relative_to(repo).as_posix()
              for p in sorted((repo/"amd/benchmarks").rglob("*.hsaco"))}
    objects_by_source = defaultdict(set)
    with gzip.open(files/MANIFESTS.name) as f:
        for symbol in json.load(f)["symbols"]:
            objects_by_source[symbol["source_sha256"]].add(symbol["object_sha256"])
    if not overrides.keys() <= objects_by_source.keys():
        raise ValueError("Stale source bindings")
    index = {}
    with ZipFile(files/IMAGES.name, "w") as bundle:
        for sha, digests in sorted(objects_by_source.items()):
            entry = index[sha] = overrides.get(sha, {"sha256": sha}).copy()
            if sha in native:
                entry["path"] = native[sha]
            path = repo/native[sha] if sha in native else sources/sha
            original = path.read_bytes()
            if hashlib.sha256(original).hexdigest() != sha:
                raise ValueError(f"Wrong measured input {sha}")
            if sha in overrides:
                before = repo/entry["path"] if "path" in entry else sources/entry["sha256"]
                default = before.read_bytes()
                if hashlib.sha256(default).hexdigest() != entry["sha256"]:
                    raise ValueError(f"Wrong baseline input {before.name}")
                entry["offsets"], data = difference(default, original[:], None, sha)
                save(bundle, sha+".source", data)
            for digest in sorted(digests):
                pack_one(bundle, objects, original, sha, digest)
            del original
        save(bundle, "sources.json", json.dumps(index, sort_keys=True).encode())


def pack_one(bundle, objects, original, sha, digest):
    meta = json.loads((objects/(digest+".json")).read_bytes())
    name = "{source_sha256}-{descriptor}-{generator}.idx".format(**meta)
    index = (objects/name).read_text().split()
    if (meta["arch"] != "gfx942" or meta["abi"] != "wave-clock-v1" or meta["source_sha256"] != sha
            or meta["sha256"] != digest or meta["wave_log_storage"] != "gpu-coarse" or index[4] != digest):
        raise ValueError(f"Wrong wave-clock image {digest}")
    raw = (objects/(digest+".hsaco")).read_bytes()
    offsets, data = difference(original, raw, meta, digest)
    item = dict(metadata=meta, index=" ".join(index), offsets=offsets)
    save(bundle, digest+".json", json.dumps(item, sort_keys=True).encode())
    save(bundle, digest+".delta", data)
