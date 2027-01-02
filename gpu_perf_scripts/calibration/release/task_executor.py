"""Declare prebuilt calibration work and execute one locally verified configuration."""

import fcntl
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import sqlite3
import sys
from tempfile import TemporaryDirectory
import time
from types import SimpleNamespace
import zlib

import pool_plan
import sample_build
import workflow


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
TARGETS = sample_build.TARGETS
# The largest configurations take several days.
SIMULATION_SECONDS = 7*24*3600
COMMAND = r"""set -eu
cleanup() {
    for file in stage.sh runtime.tar.gz source.tar.gz sample.gz; do
        if [ ! -L "$file" ] && [ -f "$file" ]; then rm -f "$file"; fi
    done
}
trap cleanup EXIT
test ! -L stage.sh && test -f stage.sh || exit 1
printf '%s  stage.sh\n' "$STAGE_SHA" | if command -v sha256sum >/dev/null; then
    sha256sum -c -
else
    shasum -a 256 -c -
fi >/dev/null
/bin/sh stage.sh"""

# This is the only bootstrap code that runs before the bundled Python starts.
# Delivery as one immutable job file avoids copying it into every task row.
BOOTSTRAP = r"""set -eu
umask 077
tmp=
cleanup() {
    if [ -n "$tmp" ]; then rm -rf "$tmp"; fi
}
trap cleanup EXIT
case "$(uname -s)-$(uname -m)" in
    Linux-aarch64|Linux-arm64) platform=linux_arm64; tool=$TOOL_SHA_LINUX_ARM64; binary=$BIN_SHA_LINUX_ARM64 ;;
    Linux-x86_64) platform=linux_x86_64; tool=$TOOL_SHA_LINUX_X86_64; binary=$BIN_SHA_LINUX_X86_64 ;;
    Darwin-arm64) platform=macos_arm64; tool=$TOOL_SHA_MACOS_ARM64; binary=$BIN_SHA_MACOS_ARM64 ;;
    Darwin-x86_64) platform=macos_x86_64; tool=$TOOL_SHA_MACOS_X86_64; binary=$BIN_SHA_MACOS_X86_64 ;;
    *) echo 'Unsupported native platform' >&2; exit 1 ;;
esac
case "$tool" in ''|*[!0-9a-f]*) exit 1 ;; esac
test "${#tool}" -eq 64
cache="$HOME/.cache/mgpusim-calibration/v2/$platform"
runtime="$cache/python-$tool"
test ! -L runtime.tar.gz && test -f runtime.tar.gz || exit 1
if [ ! -x "$runtime/python/bin/python3" ]; then
    printf '%s  runtime.tar.gz\n' "$tool" | if command -v sha256sum >/dev/null; then
        sha256sum -c -
    else
        shasum -a 256 -c -
    fi >/dev/null
    mkdir -p "$cache"
    tmp=$(mktemp -d "$cache/staging.XXXXXXXX")
    tar -xzf runtime.tar.gz -C "$tmp"
    "$tmp/python/bin/python3" -I -B -c '
import fcntl, os, sys
src, dst = sys.argv[1:]
with open(dst + ".lock", "a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    if not os.path.exists(dst):
        os.rename(src, dst)
' "$tmp" "$runtime"
    # Discard the losing extraction immediately if another task won the race.
    cleanup
    tmp=
fi
rm -f runtime.tar.gz
export PATH="$runtime/python/bin:$PATH"
"$runtime/python/bin/python3" -I -B - "$cache" "$binary" <<'MGPU_STAGE'
"""


def stage_file():
    return (BOOTSTRAP + (HERE / "task_stage.py").read_text() + "\nMGPU_STAGE\n").encode()


def runtime_name(sample, target):
    prefix = "runtime-tier5" if sample in sample_build.INFERENCE else "runtime"
    return f"{prefix}-{target}.tar.gz"


def work(run, revision, series, index, fingerprint, resources, sample, files):
    if not re.fullmatch("[A-Za-z0-9_]+", sample):
        raise ValueError("Invalid sample name")

    def digest(name):
        value = files[name]
        if not re.fullmatch("[0-9a-f]{64}", value):
            raise ValueError(f"Invalid SHA-256 for {name}")
        return value

    env = {
        "MGPU_RUN_KEY": run, "MGPU_REVISION": revision, "MGPU_SAMPLE": sample,
        "MGPU_SERIES": str(series), "MGPU_INDEX": str(index),
        "MGPU_FINGERPRINT": fingerprint,
        "SOURCE_SHA": digest("source.tar.gz"), "STAGE_SHA": digest("stage.sh"),
    }
    for target in TARGETS:
        env["TOOL_SHA_" + target.upper()] = digest(runtime_name(sample, target))
        env["BIN_SHA_" + target.upper()] = digest(f"{sample}-{target}.gz")
    inputs = {"source.tar.gz": "source.tar.gz", "stage.sh": "stage.sh",
              "runtime.tar.gz": runtime_name(sample, "{os}_{arch}"),
              "sample.gz": sample + "-{os}_{arch}.gz"}
    # No supervisor credentials or inherited tooling configuration in the
    # bootstrap process, fixture helpers or simulation.
    fields = " ".join(f'{key}="${key}"' for key in env)
    command = ('exec /usr/bin/env -i HOME="$HOME" PATH="$PATH" TMPDIR="${TMPDIR:-/tmp}" '
               + fields + " /bin/sh -c " + shlex.quote(COMMAND))
    return {"command": command, "env": env, "inputs": inputs, "resources": resources}


def series_at(cache, key, number):
    """Index the million-dispatch reference once per revision and device."""
    device = key.split("-")[1]
    path = cache / (device + ".sqlite3")
    if not path.exists():
        with (cache / (device + ".lock")).open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            if not path.exists():
                rows = workflow.pool_reference(key)["series"]
                with TemporaryDirectory(dir=cache) as tmp:
                    index = Path(tmp) / "index"
                    db = sqlite3.connect(index)
                    try:
                        db.execute("CREATE TABLE series (id INTEGER PRIMARY KEY, data BLOB)")
                        db.executemany("INSERT INTO series VALUES (?, ?)", (
                            (i, zlib.compress(json.dumps(row).encode(), 1)) for i, row in enumerate(rows)))
                        db.commit()
                    finally:
                        db.close()
                    index.rename(path)
    db = sqlite3.connect(path)
    try:
        row = db.execute("SELECT data FROM series WHERE id=?", (number,)).fetchone()
        if row is None:
            raise ValueError("Invalid series")
        return json.loads(zlib.decompress(row[0]))
    finally:
        db.close()


def selected(cache, env):
    key = env["MGPU_RUN_KEY"]
    if not workflow.RUN_KEY.fullmatch(key) or not key.startswith(("mgpusim-mi300x-", "mgpusim-mi355x-")):
        raise ValueError("Invalid calibration run")
    series, index = int(env["MGPU_SERIES"]), int(env["MGPU_INDEX"])
    row = series_at(cache, key, series)
    if not 0 <= index < len(row["cases"]):
        raise ValueError("Invalid case index")
    case = row["cases"][index]
    # Hash exactly as the producer does, using only the trusted local reference.
    identity = next(pool_plan.tasks({series: dict(row, cases=[case])}))[3]
    if identity != env["MGPU_FINGERPRINT"]:
        raise ValueError("Configuration does not match the local revision")
    return row, case


def values(row, case, result):
    if result["status"] != "complete":
        raise ValueError(result["status"] + ": " + workflow.bounded_reason(result["reason"]))
    points = workflow.case_points(row, case, result)
    if not points or any("statuses" in p for p in points):
        raise ValueError("Dispatch sequence or timing failed validation")
    return {"values": [{"mgpusim": p["values"]["mgpusim"]} for p in points]}


def execute(cache, output, binary):
    os.environ.update(GITHUB_WORKSPACE=str(ROOT), GOWORK="off")
    row, case = selected(cache, os.environ)
    sample = row["sample"]
    task = SimpleNamespace(series=int(os.environ["MGPU_SERIES"]))
    # Serialize fixture creation for a shared cache, never simulation.
    name = "tier5" if sample in sample_build.INFERENCE else sample
    with (cache / (name + ".lock")).open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        fixture = cache / ("fixture-" + name)
        ready = fixture / ".ready"
        # Some fixture helpers write env before the complete toolchain is
        # installed. Recover an interrupted first setup on the next claim.
        if fixture.exists() and not ready.exists():
            shutil.rmtree(fixture)
        binary, env = sample_build.prepare(cache, task, sample, case, time.monotonic() + 3600,
                                           prebuilt=binary)
        if fixture.exists():
            ready.touch()
    with TemporaryDirectory(dir=output.parent) as tmp:
        directory = Path(tmp) / "output"
        result = workflow.run_case(binary, case, directory, SIMULATION_SECONDS,
                                   env=env, recover_prefix=False, raise_on_interrupt=True,
                                   device=row.get("device", "mi300x"))
        # Only the simulator log from this private attempt, never the
        # fixture setup, command line or worker environment.
        log = directory / "stdout.log"
        if result["status"] != "complete" and not log.is_symlink() and log.is_file():
            print(workflow.log_tail(log), file=sys.stderr, flush=True)
        body = json.dumps(values(row, case, result), allow_nan=False, separators=(",", ":"))
        scratch = Path(tmp)/"result.json"
        scratch.write_text(body)
        scratch.replace(output)


if __name__ == "__main__":
    execute(Path(sys.argv[1]), Path(sys.argv[2]), Path(sys.argv[3]))
