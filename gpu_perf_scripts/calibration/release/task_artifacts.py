"""Build and upload immutable inputs for Calibration Report tasks."""

import argparse
import hashlib
from http.client import HTTPException
import json
import os
from pathlib import Path
import re
import subprocess
import time
from urllib.request import urlopen

from benchmark_names import canonical_name
import sample_build
from task_api import TaskAPI, ensure_uploaded, report_site
import task_executor
import workflow


# GitHub release asset digests for astral-sh/python-build-standalone 20261215.
# hipBLASLt uses 3.14's stdlib zstd. Only Tier 5 needs 3.13 for its pinned
# NumPy 2.2.6 wheels. Both runtimes use the same native platform names.
PYTHON = {
    "linux_arm64": ("aarch64-unknown-linux-gnu", "0d5e1d3b73331d78d11d2d8653f20fb6efb1ac2fac62845cd7fdd87dc2da2758"),
    "linux_x86_64": ("x86_64-unknown-linux-gnu", "af8720bd1e0d71d84f3da6cbf0d8ac93fc1bc381e868f173c880a3f134bd0b19"),
    "macos_arm64": ("aarch64-apple-darwin", "31560ea435133f1f81691492e56a84471e618ce242a835eb87e24c79c57c993c"),
    "macos_x86_64": ("x86_64-apple-darwin", "9e108fdb39f20ebcd1e618c3ece8d34e9b98731429e5f81729c867e94604b191"),
}
TIER5_DIGESTS = {
    "linux_arm64": "6ba18019c976442543df14609e3c8d32943a85dff417900cea3fc9290a61748d",
    "linux_x86_64": "ff74eb4cbfedf13968cb04545b4626bbcd1c05bf976f7dbaa625cb5143ef44b7",
    "macos_arm64": "d48c41b0e03bb060c3a87e18b00e4b1947671fb0286fa6c9066e1637f40c82c8",
    "macos_x86_64": "f42a1c210e73a27dcbecb5bafc0ef6733b5d9f2606c73fc714ecef3e3428cfc0",
}


def runtime_files(sample=None):
    base = "https://github.com/astral-sh/python-build-standalone/releases/download/20261215"
    tier5 = sample in sample_build.INFERENCE
    version = "3.13.18" if tier5 else "3.14.11"
    return {
        task_executor.runtime_name(sample, target): {
            "url": f"{base}/cpython-{version}%2B20261215-{platform}-install_only_stripped.tar.gz",
            "sha256": TIER5_DIGESTS[target] if tier5 else digest,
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


def runtimes(names):
    return {name: spec for sample in names for name, spec in runtime_files(sample).items()}


def download_runtime(spec, destination):
    # Fetch from the pinned upstream release in the credential-free build.
    for delay in (0, 2, 5):
        if delay:
            time.sleep(delay)
        try:
            with urlopen(spec["url"], timeout=120) as response, destination.open("wb") as output:
                digest = hashlib.sha256()
                for chunk in iter(lambda: response.read(1 << 20), b""):
                    output.write(chunk)
                    digest.update(chunk)
                if digest.hexdigest() == spec["sha256"]:
                    return
        except (OSError, HTTPException):
            continue
    raise OSError(f"Could not verify Python runtime {destination.name}")


def checksum(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def build(revision, names, output):
    if not re.fullmatch("[0-9a-f]{40}", revision):
        raise ValueError("Expected a pinned commit SHA")
    output.mkdir(parents=True, exist_ok=False)
    root = task_executor.ROOT
    files = {}
    for target in sample_build.TARGETS:
        for sample in names:
            name = f"{sample}-{target}.gz"
            print(f"Building {name}", flush=True)
            blob = sample_build.compile_native(root, revision, sample, target)
            (output / name).write_bytes(blob)
            files[name] = hashlib.sha256(blob).hexdigest()
    # Only committed files, independent of the runner's environment. Preserve
    # the extraction layout expected by task_stage.py.
    source = output / "source.tar.gz"
    subprocess.run(["git", "archive", "--format=tar.gz", f"--prefix=mgpusim-{revision}/",
                    "-o", source.resolve(), revision], cwd=root, check=True)
    files[source.name] = checksum(source)
    stage = output / "stage.sh"
    stage.write_bytes(task_executor.stage_file())
    files[stage.name] = checksum(stage)
    for name, spec in runtimes(names).items():
        download_runtime(spec, output / name)
        files[name] = spec["sha256"]
    (output / "manifest.json").write_text(json.dumps({"revision": revision, "files": files}, sort_keys=True))


def select_files(names, files):
    required = {f"{sample}-{target}.gz" for sample in names for target in sample_build.TARGETS}
    pinned = {name: spec["sha256"] for name, spec in runtimes(names).items()}
    pinned["stage.sh"] = hashlib.sha256(task_executor.stage_file()).hexdigest()
    selected = {}
    for name in sorted(required | set(pinned) | {"source.tar.gz"}):
        digest = files.get(name)
        if (not isinstance(digest, str) or not re.fullmatch("[0-9a-f]{64}", digest)
                or (name in pinned and digest != pinned[name])):
            raise ValueError(f"Invalid or missing artifact for {name}")
        selected[name] = digest
    return selected


def upload(revision, names, output, api):
    published = output / "published.json"
    published.unlink(missing_ok=True)
    manifest = json.loads((output / "manifest.json").read_text())
    files = select_files(names, manifest["files"])
    if manifest["revision"] != revision or manifest["files"] != files or not names:
        raise ValueError("The build does not match this revision and sample selection")
    for name, digest in files.items():
        path = output / name
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"Expected a regular build artifact for {name}")
        with path.open("rb") as stream:
            size = os.fstat(stream.fileno()).st_size
            if not size or hashlib.file_digest(stream, "sha256").hexdigest() != digest:
                raise ValueError(f"Invalid build artifact for {name}")
            print(f"Checking project artifact {name}", flush=True)
            ensure_uploaded(api, name, stream, size, digest)
    pending = output / "published.tmp"
    pending.write_text(json.dumps(manifest, sort_keys=True))
    pending.replace(published)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("build", "upload"))
    parser.add_argument("--device", choices=("mi300x", "mi355x", "both"), required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    revision = os.environ["GITHUB_SHA"]
    names = samples(args.device, os.environ.get("BENCHMARK"))
    if args.command == "build":
        build(revision, names, args.output)
    else:
        api = TaskAPI(os.environ.pop("CALIBRATION_REPORT_PROJECT_TOKEN", None), report_site() + "/api/tasks")
        upload(revision, names, args.output, api)


if __name__ == "__main__":
    main()
