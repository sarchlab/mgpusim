"""Declare source-based SLAIM work and execute one locally verified configuration."""

import fcntl
from functools import lru_cache
import hashlib
import json
import os
from pathlib import Path
import re
import resource
import shutil
import sqlite3
import sys
from tempfile import TemporaryDirectory
import time
from types import SimpleNamespace
from urllib.request import urlopen
import zlib

import pool_plan
import sample_build
import workflow


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
COMMAND = "exec python3 -I - <<'MGPU_STAGE'\n" + (HERE / "task_stage.py").read_text() + "MGPU_STAGE\n"
INPUTS = {"source.tar.gz": "source.tar.gz"}


def source_url(revision):
    if not re.fullmatch("[a-f0-9]{40}", revision):
        raise ValueError("Expected a pinned commit")
    return "https://codeload.github.com/sarchlab/mgpusim/tar.gz/" + revision


@lru_cache(maxsize=1)
def input_files(revision):
    """Pin a single public archive across both devices and all platforms."""
    url = source_url(revision)
    with urlopen(url, timeout=120) as response:
        digest = hashlib.file_digest(response, "sha256").hexdigest()
    return {"source.tar.gz": {"url": url, "sha256": digest}}


def work(run, revision, series, index, fingerprint, resources):
    env = {
        "MGPU_RUN_KEY": run, "MGPU_REVISION": revision,
        "MGPU_SERIES": str(series), "MGPU_INDEX": str(index),
        "MGPU_FINGERPRINT": fingerprint,
        "SOURCE_SHA": input_files(revision)["source.tar.gz"]["sha256"],
    }
    return {"command": COMMAND, "env": env, "inputs": INPUTS, "resources": resources}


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


def execute(cache, output):
    os.environ.update(GITHUB_WORKSPACE=str(ROOT), GOWORK="off")
    row, case = selected(cache, os.environ)
    sample = row["sample"]
    task = SimpleNamespace(series=int(os.environ["MGPU_SERIES"]))
    # Compile once and serialize fixture creation, never simulation. Keep
    # builds in this task's process group so cancellation covers all children.
    name = "tier5" if sample in sample_build.INFERENCE else sample
    with (cache / (name + ".lock")).open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        fixture = cache / ("fixture-" + name)
        ready = fixture / ".ready"
        # Some fixture helpers write env before the complete toolchain is
        # installed. Recover an interrupted first setup on the next claim.
        if fixture.exists() and not ready.exists():
            shutil.rmtree(fixture)
        binary, env = sample_build.prepare(cache, task, sample, case, time.monotonic() + 3600)
        if fixture.exists():
            ready.touch()
    with TemporaryDirectory(dir=output.parent) as tmp:
        result = workflow.run_case(binary, case, Path(tmp)/"output", 24*3600,
                                   env=env, recover_prefix=False, raise_on_interrupt=True,
                                   device=row.get("device", "mi300x"))
        body = json.dumps(values(row, case, result), allow_nan=False, separators=(",", ":"))
        scratch = Path(tmp)/"result.json"
        scratch.write_text(body)
        scratch.replace(output)


if __name__ == "__main__":
    destination = Path(sys.argv[2])
    try:
        execute(Path(sys.argv[1]), destination)
    finally:
        if "MGPUSIM_LAB_WORKER" not in os.environ:
            # This interpreter handles exactly one attempt. ru_maxrss for
            # children is the largest child RSS, not a cumulative sum.
            peak = resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss
            unit = 1024*1024 if sys.platform == "darwin" else 1024
            destination.with_name("peak").write_text(str((peak + unit - 1) // unit))
