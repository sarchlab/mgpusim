"""Run with the verified Python distribution in the calibration task directory."""
from contextlib import contextmanager
import fcntl
import gzip
import hashlib
import os
from pathlib import Path
import re
import shutil
import stat
import sys
import tarfile
from tempfile import TemporaryDirectory


@contextmanager
def staged_file(name):
    """Unlink only a task-local regular copy, even on a cache hit."""
    try:
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except OSError as error:
        raise SystemExit(f"Expected regular staged {name}") from error
    with os.fdopen(fd, "rb") as stream:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise ValueError(f"Expected regular staged {name}")
        os.unlink(name)
        yield stream


def verify(stream, digest):
    if hashlib.file_digest(stream, "sha256").hexdigest() != digest:
        raise ValueError("Staged input checksum mismatch")
    stream.seek(0)


def stage(cache, revision, source_sha, sample, binary_sha):
    if not re.fullmatch("[a-f0-9]{40}", revision) or not re.fullmatch("[a-f0-9]{64}", source_sha):
        raise ValueError("Invalid source identity")
    if not re.fullmatch("[A-Za-z0-9_]+", sample) or not re.fullmatch("[a-f0-9]{64}", binary_sha):
        raise ValueError("Invalid sample identity")
    root = cache / source_sha
    root.mkdir(mode=0o700, parents=True, exist_ok=True)
    source = root / ("mgpusim-" + revision)
    binary = root / binary_sha / sample
    # Atomic publication in the shared host cache. Never run a partial
    # extraction and never cross sample, revision or native platform.
    with staged_file("source.tar.gz") as stream, (root / "source.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if not source.exists():
            verify(stream, source_sha)
            with TemporaryDirectory(dir=root) as tmp:
                with tarfile.open(fileobj=stream, mode="r:gz") as tar:
                    tar.extractall(tmp, filter="data")
                (Path(tmp) / source.name).rename(source)
    binary.parent.mkdir(mode=0o700, exist_ok=True)
    with staged_file("sample.gz") as stream, (binary.parent / "sample.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if not binary.exists():
            verify(stream, binary_sha)
            with TemporaryDirectory(dir=root) as tmp:
                executable = Path(tmp) / sample
                with gzip.open(stream, "rb") as src, executable.open("wb") as dest:
                    shutil.copyfileobj(src, dest)
                executable.chmod(0o700)
                executable.rename(binary)
    return source, binary


def main():
    cache, binary_sha = sys.argv[1:]
    env = os.environ
    source, binary = stage(Path(cache), env["MGPU_REVISION"], env["SOURCE_SHA"],
                           env["MGPU_SAMPLE"], binary_sha)
    script = source / "gpu_perf_scripts/calibration/release/task_executor.py"
    output = Path.cwd() / "result.json"
    os.chdir(source)
    public = ("PATH", "HOME", "TMPDIR", "LANG", "MGPU_RUN_KEY",
              "MGPU_SERIES", "MGPU_INDEX", "MGPU_FINGERPRINT")
    child = {k: env[k] for k in public if k in env}
    child.update(MGPUSIM_LAB_WORKER="1", GOMAXPROCS="1")
    os.execve(sys.executable, [sys.executable, "-B", "-s", script, source.parent, output, binary], child)


if __name__ == "__main__":
    main()
