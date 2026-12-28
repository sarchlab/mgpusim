"""Pin the simulated code to the pool revision while upgrading the controller."""
import filecmp
import gzip
import hashlib
import json
from itertools import combinations
import os
from pathlib import Path
import re
import subprocess
from tempfile import TemporaryDirectory

import workflow
import wave_reference

RELEASE = Path(__file__).resolve().parent
ROOT = RELEASE.parents[2]
# SLAIM's {os}_{arch} in CLI archive order, mapped to (GOOS, GOARCH).
TARGETS = {
    "linux_arm64": ("linux", "arm64"),
    "linux_x86_64": ("linux", "amd64"),
    "macos_arm64": ("darwin", "arm64"),
    "macos_x86_64": ("darwin", "amd64"),
}


def runtimes(args):
    if not args.prebuilt_runtime and not args.macos_runtime:
        return {}
    if not args.prebuilt_runtime or not args.macos_runtime:
        raise ValueError("Prebuilt delivery requires both --prebuilt-runtime and --macos-runtime. "
                         "Resume older jobs with the original dispatcher.")
    archives = [*args.prebuilt_runtime, *args.macos_runtime]
    for path in archives:
        if not path.is_file() or not path.stat().st_size:
            raise ValueError(f"Missing or empty prebuilt runtime: {path}")
    if any(filecmp.cmp(a, b, shallow=False) for a, b in combinations(archives, 2)):
        raise ValueError("Each OS and architecture requires a distinct runtime archive")
    return dict(zip(TARGETS, archives, strict=True))


def checkout(args):
    root = args.simulation_root.resolve() if args.simulation_root else ROOT
    if root != ROOT:
        if not args.prebuilt_runtime:
            raise ValueError("--simulation-root requires prebuilt delivery")
        if subprocess.check_output(["git", "status", "--porcelain"], cwd=ROOT):
            raise ValueError("Use a clean dispatcher checkout")
        mi355x = args.run_key.startswith("mgpusim-mi355x-")
        references = [RELEASE.parent / "mi355x/reference.json.gz"] if mi355x else workflow.REFERENCES
        if not mi355x:
            # The binary embeds release catalogs while helpers consume copies
            # from the dispatcher archive. They must agree before we claim.
            references = [*references, *wave_reference.FILES,
                          *(ROOT / p for p in wave_reference.embedded_files()),
                          RELEASE / "mi300x-tier5.json.gz", RELEASE / "prepare_gfx942.py",
                          ROOT / "amd/benchmarks/hipblaslt/extract.py",
                          ROOT / "amd/benchmarks/hipblaslt/solutions.json.gz",
                          *(ROOT / "amd/benchmarks/aiter").glob("*/kernels.json")]
        for ref in references:
            pinned = root / ref.relative_to(ROOT)
            if not pinned.is_file() or ref.read_bytes() != pinned.read_bytes():
                raise ValueError(f"Reference mismatch for {ref.relative_to(ROOT)}")
        if not mi355x:
            # Every MI300X case passes this flag, even with the v1.4 reference.
            flags = root / "amd/samples/sample/flag.go"
            skew = r'(?m)^\s*(?:var\s+)?\w+\s*=\s*flag\.Bool\(\s*"mi300x-xcd-skew"\s*,'
            if not flags.is_file() or not re.search(skew, flags.read_text()):
                raise ValueError("MI300X --simulation-root lacks -mi300x-xcd-skew. "
                                 "Use the original dispatcher for this pool.")
    return root


def source(revision, args):
    if args.prebuilt_runtime:
        # No hardware readings or simulator sources in the prebuilt delivery.
        files = subprocess.check_output([
            "git", "ls-files", "gpu_perf_scripts/calibration/release/*.py",
            "gpu_perf_scripts/calibration/release/pool_fixture.sh",
            "amd/benchmarks/hipblaslt/extract.py", "amd/benchmarks/hipblaslt/solutions.json.gz",
            "amd/benchmarks/aiter/*/kernels.json",
        ], cwd=ROOT, text=True).splitlines()
        if not args.run_key.startswith("mgpusim-mi355x-"):
            files.extend(str(p.relative_to(ROOT)) for p in wave_reference.FILES)
            files.extend(wave_reference.embedded_files())
        return subprocess.check_output(["git", "archive", "--format=tar.gz", "HEAD",
                                        *(f for f in files if "/test" not in f)], cwd=ROOT)
    return subprocess.check_output([
        "git", "archive", "--format=tar.gz", revision, "go.mod", "go.sum", "internal",
        "amd/*.*", "gpu_perf_scripts/calibration",
    ], cwd=ROOT)


def build(args, revision, sample, target):
    if not re.fullmatch("[A-Za-z0-9_]+", sample):
        raise ValueError("Invalid sample name")
    root = args.simulation_root or ROOT
    if (subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=root, text=True).strip() != revision
            or subprocess.check_output(["git", "status", "--porcelain"], cwd=root)):
        raise ValueError("Simulator checkout changed")
    env = {k: os.environ[k] for k in ("HOME", "PATH", "TMPDIR", "USER") if k in os.environ}
    goos, goarch = TARGETS[target]
    env.update(GOWORK="off", CGO_ENABLED="0", GOOS=goos, GOMAXPROCS="3", GOARCH=goarch)
    with TemporaryDirectory() as tmp:
        binary = Path(tmp)/"sample"
        subprocess.run(["go", "build", "-tags=calibration", "-trimpath", "-ldflags=-s -w", "-o", binary,
                        "./amd/samples/" + sample], env=env, cwd=root, check=True, timeout=600)
        return gzip.compress(binary.read_bytes(), compresslevel=2, mtime=0)


def send(api, path, name, data):
    api.request(f"{path}/inputs/{name}", data)
    return hashlib.sha256(data).hexdigest()


def tier5():
    with gzip.open(RELEASE / "mi300x-tier5.json.gz") as source:
        meta = json.load(source)
    return json.dumps({k: meta[k] for k in ("weights_revision", "archive_sha256")})
