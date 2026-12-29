"""Native executables and Python runtimes for SLAIM task-source jobs."""

import argparse
import hashlib
import json
import os
from pathlib import Path
from types import SimpleNamespace

from benchmark_names import canonical_name
import slaim_artifacts
import workflow


# GitHub release asset digests for astral-sh/python-build-standalone 20261215.
# The stripped CPython 3.14 installation includes compression.zstd, so these
# jobs need neither system Python nor a separate package installation.
PYTHON = {
    "linux_arm64": ("aarch64-unknown-linux-gnu", "0d5e1d3b73331d78d11d2d8653f20fb6efb1ac2fac62845cd7fdd87dc2da2758"),
    "linux_x86_64": ("x86_64-unknown-linux-gnu", "af8720bd1e0d71d84f3da6cbf0d8ac93fc1bc381e868f173c880a3f134bd0b19"),
    "macos_arm64": ("aarch64-apple-darwin", "31560ea435133f1f81691492e56a84471e618ce242a835eb87e24c79c57c993c"),
    "macos_x86_64": ("x86_64-apple-darwin", "9e108fdb39f20ebcd1e618c3ece8d34e9b98731429e5f81729c867e94604b191"),
}


def runtime_files():
    base = "https://github.com/astral-sh/python-build-standalone/releases/download/20261215"
    return {
        f"runtime-{target}.tar.gz": {
            "url": f"{base}/cpython-3.14.11%2B20261215-{platform}-install_only_stripped.tar.gz",
            "sha256": digest,
        }
        for target, (platform, digest) in PYTHON.items()
    }


def samples(device, benchmark):
    """Build shared samples once even if selected by both reference catalogs."""
    devices = ("mi300x", "mi355x") if device == "both" else (device,)
    names = set()
    # A filtered preview can match just one device. The producer still submits
    # the matching device and reports the missing selection on the other one.
    benchmark = canonical_name(benchmark)
    for target in devices:
        reference = workflow.pool_reference(f"mgpusim-{target}-build")
        names.update(row["sample"] for row in workflow.matrix_rows(reference, None)
                     if not benchmark or row["benchmark"] == benchmark)
    if not names:
        raise ValueError("No matching calibration jobs")
    return sorted(names)


def build(revision, names, output):
    files = {}
    output.mkdir(parents=True, exist_ok=False)
    options = SimpleNamespace(simulation_root=None)
    for target in slaim_artifacts.TARGETS:
        for sample in names:
            name = f"{sample}-{target}.gz"
            print(f"Building {name}", flush=True)
            blob = slaim_artifacts.build(options, revision, sample, target)
            (output / name).write_bytes(blob)
            files[name] = {"sha256": hashlib.sha256(blob).hexdigest()}
    # Only a complete build has a manifest. The publisher adds each file's
    # public URL after checking its uploaded digest, before submitting jobs.
    (output / "manifest.json").write_text(json.dumps({"revision": revision, "files": files}, sort_keys=True))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--device", choices=("mi300x", "mi355x", "both"), required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    build(os.environ["GITHUB_SHA"], samples(args.device, os.environ.get("BENCHMARK")), args.output)


if __name__ == "__main__":
    main()
