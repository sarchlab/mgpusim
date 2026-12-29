"""Bootstrap a SLAIM task. Embedded verbatim in each task's shell command."""
import fcntl
import hashlib
import os
from pathlib import Path
import platform
import re
import stat
import sys
import tarfile
from tempfile import TemporaryDirectory


def stage(cache, stream, revision, digest):
    if not re.fullmatch("[a-f0-9]{40}", revision) or not re.fullmatch("[a-f0-9]{64}", digest):
        raise ValueError("Invalid source identity")
    root = cache / digest
    root.mkdir(mode=0o700, parents=True, exist_ok=True)
    source = root / ("mgpusim-" + revision)
    # SLAIM stages a checked input per attempt. Extract a given archive only
    # once on this host, even for simultaneous claims and after interruptions.
    with (root / "source.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if not source.exists():
            with TemporaryDirectory(dir=root) as tmp:
                if hashlib.file_digest(stream, "sha256").hexdigest() != digest:
                    raise ValueError("Source checksum mismatch")
                stream.seek(0)
                with tarfile.open(fileobj=stream, mode="r:gz") as tar:
                    tar.extractall(tmp, filter="data")
                (Path(tmp) / source.name).rename(source)
    return source


def main():
    if sys.version_info < (3, 11) or not hasattr(tarfile, "data_filter"):
        raise SystemExit("Expected Python 3.11.4+ with tarfile.data_filter")
    system, arch = platform.system(), platform.machine().lower()
    if system not in ("Linux", "Darwin") or arch not in ("amd64", "x86_64", "arm64", "aarch64"):
        raise SystemExit("Expected native Linux or macOS on ARM64 or x86-64")
    os.umask(0o077)
    cache = Path.home() / ".cache" / "mgpusim-calibration" / "v1"
    # A shared home can serve machines with incompatible native binaries.
    cache = cache / (system + "-" + arch)
    env = os.environ
    # SLAIM copies inputs into this attempt's private working directory.
    # Drop only that copy, including after a failed checksum or a cache hit.
    archive = Path("source.tar.gz")
    try:
        fd = os.open(archive, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as error:
        raise SystemExit("Expected a regular staged source.tar.gz") from error
    with os.fdopen(fd, "rb") as stream:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise SystemExit("Expected a regular staged source.tar.gz")
        archive.unlink()
        source = stage(cache, stream, env["MGPU_REVISION"], env["SOURCE_SHA"])
    script = source / "gpu_perf_scripts/calibration/release/task_executor.py"
    output = Path.cwd() / "result.json"
    os.chdir(source)
    public = ("PATH", "HOME", "TMPDIR", "LANG", "MGPU_RUN_KEY",
              "MGPU_SERIES", "MGPU_INDEX", "MGPU_FINGERPRINT")
    child = {k: env[k] for k in public if k in env}
    child.update(MGPUSIM_LAB_WORKER="1", GOMAXPROCS="1")
    os.execve(sys.executable, [sys.executable, "-B", "-s", script, source.parent, output], child)


if __name__ == "__main__":
    main()
