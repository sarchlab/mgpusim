"""Build a simulator sample and prepare its pinned inputs, without database access."""

import gzip
import os
import re
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import time

from build_tier5_reference import FIRST_CASE
import lab_memory
from prepare_gfx942 import DIGESTS

INFERENCE = ("tinystories_inference", "smollm2_inference")


TARGETS = {
    "linux_arm64": ("linux", "arm64"),
    "linux_x86_64": ("linux", "amd64"),
    "macos_arm64": ("darwin", "arm64"),
    "macos_x86_64": ("darwin", "amd64"),
}


def compile_native(root, revision, sample, target):
    if not re.fullmatch("[A-Za-z0-9_]+", sample):
        raise ValueError("Invalid sample name")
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


def prepare(root, task, sample, case, deadline, slot=None, *, lab=False, prebuilt=None):
    env = dict(os.environ)
    env.pop("CALIBRATION_REPORT_DSN", None)
    if lab:
        env["MGPUSIM_LAB_WORKER"] = "1"
    prefix = lab_memory.prefix(slot)
    binary = root / sample
    if prebuilt is not None:
        if prebuilt.name != sample or not prebuilt.is_file() or not os.access(prebuilt, os.X_OK):
            raise ValueError("Missing or mismatched prebuilt sample")
        binary = prebuilt
    elif not binary.exists():
        # An interrupted build must not leave a partial binary in a shared cache.
        with TemporaryDirectory(dir=root) as tmp:
            staging = Path(tmp) / sample
            subprocess.run(prefix + ["go", "build", "-o", staging, "-tags=calibration", f"./amd/samples/{sample}"],
                           check=True, env=env, start_new_session=lab, timeout=max(1, deadline-time.monotonic()))
            staging.replace(binary)

    tier5 = sample in INFERENCE
    if tier5 or sample in DIGESTS or sample == "hipblaslt_gemm" or sample.startswith("aiter_"):
        name = "tier5" if tier5 else sample
        folder = root / f"fixture-{name}"
        folder.mkdir(exist_ok=True)
        entries = folder / "env"
        if tier5 or not entries.exists():
            helper = Path(__file__).resolve().with_name("pool_fixture.sh")
            subprocess.run(prefix + ["bash", helper, name, str(task.series), str(case["case"]-FIRST_CASE)],
                           cwd=folder, env=env, check=True, start_new_session=lab,
                           timeout=max(1, deadline-time.monotonic()))
        env.update(line.split("=", 1) for line in entries.read_text().splitlines())
    return binary, env
