"""Run one whole simulator configuration at a time on a hosted runner."""

import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
from threading import Event, Thread
import time

from build_tier5_reference import FIRST_CASE
import pool_db
from pool_db import FULL, GUARD, MIN_START
from prepare_gfx942 import DIGESTS
import report_db
import workflow


def prepare(root, task, sample, case, deadline):
    env = dict(os.environ)
    env.pop("CALIBRATION_REPORT_DSN", None)
    binary = root / sample
    if not binary.exists():
        subprocess.run(["go", "build", "-o", binary, f"./amd/samples/{sample}"],
                       check=True, env=env, timeout=max(1, deadline-time.monotonic()))

    tier5 = sample in ("tinystories_inference", "smollm2_inference")
    if tier5 or sample in DIGESTS or sample == "hipblaslt_gemm" or sample.startswith("aiter_"):
        name = "tier5" if tier5 else sample
        folder = root / f"fixture-{name}"
        folder.mkdir(exist_ok=True)
        entries = folder / "env"
        if tier5 or not entries.exists():
            helper = Path(__file__).resolve().with_name("pool_fixture.sh")
            subprocess.run(["bash", helper, name, str(task.series), str(case["case"]-FIRST_CASE)],
                           cwd=folder, env=env, check=True, timeout=max(1, deadline-time.monotonic()))
        env.update(line.split("=", 1) for line in entries.read_text().splitlines())
    return binary, env


def simulate(root, task, series, case, directory, deadline):
    if task.cause:
        return {"status": "unsupported", "reason": task.cause}, "skipped", 0

    binary, env = prepare(root, task, series["sample"], case, deadline)
    start = time.monotonic()
    budget = deadline-start
    if budget < MIN_START:
        return None
    result = workflow.run_case(binary, case, directory, budget, env=env, recover_prefix=False)
    seconds = time.monotonic()-start
    outcome = result["status"]
    if outcome == "timeout":
        if budget < FULL:
            return None
        # Discard even a committed Tier 5 prefix. This is one atomic case.
        result = {"status": "failed",
                  "reason": f"Full configuration simulation timed out after {budget:.0f} seconds."}
    return result, outcome, seconds


def renew(stop, key, task, deadline):
    while not stop.wait(60):
        ok = report_db.transaction(lambda db: pool_db.heartbeat(db, key, task), deadline=deadline)
        if not ok:
            return


def process(key, task, series, definition, root, deadline):
    stop = Event()
    thread = Thread(target=renew, args=(stop, key, task, deadline), daemon=True)
    thread.start()
    try:
        with TemporaryDirectory(dir=root) as tmp:
            directory = Path(tmp) / "result"
            case = series["cases"][task.index]
            simulation = simulate(root, task, series, case, directory, deadline-GUARD)
            if simulation is None:
                report_db.transaction(lambda db: pool_db.defer(db, key, task), deadline=deadline)
                print(f"Deferred series {task.series} x={case['x']} for a fresh worker.", flush=True)
                return False
            result, outcome, seconds = simulation
            fixed = [k for k in definition["params"] if k != definition["scaling_param"]]
            points = workflow.case_points(series, case, result, non_scaling=fixed)
            workflow.report_case(task.series, case, result, points, directory/"stdout.log")
            if outcome == "skipped":
                for point in points:
                    point["statuses"]["mgpusim"]["symbol"] = "↷"
            if outcome == "complete" and any("mgpusim" in p.get("statuses", {}) for p in points):
                outcome = "unsupported"
            accepted = report_db.transaction(
                lambda db: pool_db.finish(db, key, task, points, outcome, seconds), deadline=deadline)
            if not accepted:
                raise RuntimeError("Lease lost. Discarding stale result.")
            return True
    finally:
        stop.set()


def worker(key, started, slot):
    # Charge checkout, build and downloads against the same six-hour clock.
    deadline = time.monotonic() + 360*60 - (time.time()-started)
    series = workflow.read_reference(workflow.REFERENCES)["series"]
    definitions = workflow.benchmark_definitions(series)
    with TemporaryDirectory(dir=os.environ["RUNNER_TEMP"]) as tmp:
        count = 0
        while deadline-time.monotonic() > GUARD+MIN_START:
            now = time.monotonic()
            remaining = deadline-now-GUARD
            task = pool_db.claim(key, remaining, remaining >= FULL,
                                 oldest=count > 0 and (slot+count) % 8 == 0)
            if not task:
                # Any blocked successors will be picked up by the worker
                # holding their predecessor or by the next round after a crash.
                return
            deadline = min(deadline, now+task.seconds_left)
            row = series[task.series]
            if not process(key, task, row, definitions[row["benchmark"]], Path(tmp), deadline):
                return
            count += 1
