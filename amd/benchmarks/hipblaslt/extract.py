"""Unpack the exact ROCm 10.2 gfx942 Tensile images used by the Go benchmark."""

import argparse
import gzip
from hashlib import sha256
import json
from pathlib import Path
import struct

CATALOG = Path(__file__).with_name("solutions.json.gz")


def unpack(data):
    if data.startswith(b"CCOB"):
        try:
            from compression.zstd import decompress
        except ImportError:
            from zstandard import decompress
        version, method, size, raw_size = struct.unpack_from("<HHQQ", data, 4)
        if (version, method, size) != (3, 1, len(data)):
            raise ValueError("Expected a Zstandard-compressed v3 Clang bundle")
        data = decompress(data[32:])
        if len(data) != raw_size:
            raise ValueError("Incomplete decompression")

    if data.startswith(b"__CLANG_OFFLOAD_BUNDLE__"):
        count, = struct.unpack_from("<Q", data, 24)
        pos = 32
        for _ in range(count):
            start, size, length = struct.unpack_from("<QQQ", data, pos)
            pos += 24
            target = data[pos:pos+length]
            pos += length
            if b"gfx942" in target:
                data = data[start:start+size]
                break
    if not data.startswith(b"\x7fELF") or data[0x30] != 0x4c:
        raise ValueError("Expected a gfx942 ELF")
    return data


def extract(directory, output):
    with gzip.open(CATALOG, "rt") as source:
        images = json.load(source)["objects"]
    output.mkdir(exist_ok=True, parents=True)
    for digest, basename in sorted(images.items()):
        data = unpack((directory / basename).read_bytes())
        if sha256(data).hexdigest() != digest:
            raise ValueError(f"{basename} differs from the benchmarked version")
        path = output / f"{digest}.co"
        path.write_bytes(data)
        print(path)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path, help="hipblaslt/library/gfx942 directory")
    parser.add_argument("output", type=Path, help="Destination directory for -catalog")
    args = parser.parse_args()
    extract(args.directory, args.output)
