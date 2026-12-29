"""Native executables and Python runtimes for SLAIM task-source jobs."""

import argparse
import hashlib
from http.client import HTTPException, HTTPSConnection
import json
import os
from pathlib import Path
import re
import time
from types import SimpleNamespace

from benchmark_names import canonical_name
import sample_build
import slaim_artifacts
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


def runtime_name(sample, target):
    prefix = "runtime-tier5" if sample in sample_build.INFERENCE else "runtime"
    return f"{prefix}-{target}.tar.gz"


def runtime_files(sample=None):
    base = "https://github.com/astral-sh/python-build-standalone/releases/download/20261215"
    tier5 = sample in sample_build.INFERENCE
    version = "3.13.18" if tier5 else "3.14.11"
    return {
        runtime_name(sample, target): {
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


HOST = "slaim.huscarl.space"


def artifact_url(digest):
    if not isinstance(digest, str) or not re.fullmatch("[a-f0-9]{64}", digest):
        raise ValueError("Invalid artifact digest")
    return f"https://{HOST}/api/artifacts/{digest}"


def ensure_uploaded(token, digest, body):
    """HEAD renews the owner's reference. Retry an ambiguous PUT from HEAD."""
    path = f"/api/artifacts/{digest}"
    delay = 0
    for backoff in (2, 5, 15, None):
        if delay:
            time.sleep(delay)
        delay = backoff
        for method in ("HEAD", "PUT"):
            connection = HTTPSConnection(HOST, timeout=180)
            headers = {"Authorization": f"Bearer {token}"}
            if method == "PUT":
                headers.update({"Content-Type": "application/octet-stream", "Content-Length": str(len(body))})
            try:
                connection.request(method, path, body if method == "PUT" else None, headers)
                response = connection.getresponse()
                status = response.status
                if method == "HEAD" and status == 404:
                    continue
                if method == "HEAD" and status == 200:
                    if (response.getheader("ETag") == f'"{digest}"'
                            and response.getheader("Content-Length") == str(len(body))):
                        return
                    raise SystemExit("SLAIM artifact HEAD returned a different hash or size")
                if method == "PUT" and status in (200, 201):
                    obj = json.loads(response.read(4096))
                    if isinstance(obj, dict) and obj.get("sha256") == digest and obj.get("size") == len(body):
                        return
                    raise SystemExit("SLAIM artifact PUT returned a different hash or size")
                # Never follow a redirect with the token or log an error body.
                if status == 413:
                    raise SystemExit("SLAIM rejected the artifact. Check its size and the owner's storage quota.")
                if status in (401, 403):
                    raise SystemExit("SLAIM denied artifact access. Check SLAIM_ARTIFACT_TOKEN.")
                if status not in (408, 429) and status < 500:
                    raise SystemExit(f"SLAIM artifact {method} failed (HTTP {status})")
                wait = response.getheader("Retry-After")
                if wait and wait.isdecimal():
                    if len(wait) > 3 or int(wait) > 120:
                        raise SystemExit("SLAIM requested a long backoff. Retry the workflow later.")
                    delay = max(delay or 0, int(wait))
            except (HTTPException, OSError, ValueError):
                pass
            finally:
                connection.close()
            break
    raise SystemExit("SLAIM artifact upload failed after retries. Retry the workflow to resume.")


def upload(revision, names, output, token):
    published = output / "published.json"
    published.unlink(missing_ok=True)
    if not token or not re.fullmatch("[!-~]+", token):
        raise SystemExit("Missing or invalid SLAIM_ARTIFACT_TOKEN")
    manifest = json.loads((output / "manifest.json").read_text())
    expected = {f"{name}-{target}.gz" for name in names for target in slaim_artifacts.TARGETS}
    if manifest["revision"] != revision or set(manifest["files"]) != expected or not expected:
        raise ValueError("The build does not match this revision and sample selection")
    for name in sorted(expected):
        path = output / name
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"Expected a regular build artifact for {name}")
        body = path.read_bytes()
        digest = hashlib.sha256(body).hexdigest()
        if not body or manifest["files"][name] != {"sha256": digest}:
            raise ValueError(f"Invalid build artifact for {name}")
        print(f"Checking SLAIM artifact {name}", flush=True)
        ensure_uploaded(token, digest, body)
        manifest["files"][name]["url"] = artifact_url(digest)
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
        upload(revision, names, args.output, os.environ.pop("SLAIM_ARTIFACT_TOKEN", None))


if __name__ == "__main__":
    main()
