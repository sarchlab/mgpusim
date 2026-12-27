"""Run one whole simulator configuration at a time on a hosted runner."""

import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
from threading import Event, Thread
import time

from build_tier5_reference import FIRST_CASE
import lab_memory
import pool_db
from pool_db import GUARD, MIN_START
from prepare_gfx942 import DIGESTS
import report_db
import workflow

# A cold build and downloads may consume part of the fresh claim. Never
# infer a workload timeout from a short run after an excessive setup delay.
MIN_FULL_SIMULATION = 320 * 60
INFERENCE = ("tinystories_inference", "smollm2_inference")


def prepare(root, task, sample, case, deadline, slot=None, *, lab=False):
    env = dict(os.environ)
    env.pop("CALIBRATION_REPORT_DSN", None)
    if lab:
        env["MGPUSIM_LAB_WORKER"] = "1"
    prefix = lab_memory.prefix(slot)
    binary = root / sample
    if not binary.exists():
        subprocess.run(prefix + ["go", "build", "-o", binary, "-tags=calibration", f"./amd/samples/{sample}"],
                       check=True, env=env, start_new_session=lab, timeout=max(1, deadline-time.monotonic()))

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


def simulate(root, task, series, case, directory, deadline, lost=None, *, lab=False, slot=None):
    if task.cause:
        return {"status": "unsupported", "reason": task.cause}, "skipped", 0

    setup_end = deadline-MIN_FULL_SIMULATION if task.full_budget and not lab else deadline
    try:
        binary, env = prepare(root, task, series["sample"], case, setup_end, slot, lab=lab)
    except subprocess.TimeoutExpired:
        if task.full_budget:
            raise
        return None
    kills = lab_memory.oom_count(slot)
    start = time.monotonic()
    budget = deadline-start
    if not lab and task.full_budget and budget < MIN_FULL_SIMULATION:
        raise TimeoutError("Setup left fewer than 320 simulation minutes")
    if not lab and budget < MIN_START:
        return None
    if lab and budget <= 0:
        raise TimeoutError("Lab setup exhausted the configuration budget")
    try:
        result = workflow.run_case(binary, case, directory, budget, env=env, recover_prefix=False,
                                   lost=lost, prefix=lab_memory.prefix(slot), lab=lab,
                                   device=series.get("device", "mi300x"))
    except subprocess.CalledProcessError:
        if lab_memory.oom_count(slot) == kills:
            raise
        result = None
    if result is None or lab_memory.oom_count(slot) > kills:
        result = {"status": "failed", "reason": "Lab cgroup recorded an OOM kill."}
    seconds = time.monotonic()-start
    outcome = result["status"]
    if outcome == "timeout":
        # Discard even a committed Tier 5 prefix. This is one atomic case.
        result = {"status": "failed",
                  "reason": f"Full configuration simulation timed out after {budget:.0f} seconds."}
    return result, outcome, seconds


def renew(stop, key, task, deadline):
    while not stop.wait(60):
        try:
            if report_db.transaction(lambda db: pool_db.heartbeat(db, key, task), deadline=deadline):
                continue
        except (report_db.psycopg.Error, TimeoutError) as error:
            print(f"::warning::Heartbeat failed: {error}", flush=True)
        stop.set()
        return


def paired_record(task, series, definition, result, outcome, seconds, log=None):
    """Pair with the checked-in hardware reference before opening the write transaction."""
    case = series["cases"][task.index]
    fixed = [k for k in definition["params"] if k != definition["scaling_param"]]
    points = workflow.case_points(series, case, result, non_scaling=fixed)
    if log is not None:
        workflow.report_case(task.series, case, result, points, log)
    if outcome == "skipped":
        for point in points:
            point["statuses"]["mgpusim"]["symbol"] = "↷"
    if outcome == "complete" and any("mgpusim" in p.get("statuses", {}) for p in points):
        outcome = "unsupported"
    return task, points, outcome, seconds


def publish(key, task, series, definition, result, outcome, seconds, log, deadline):
    record = paired_record(task, series, definition, result, outcome, seconds, log)
    accepted = report_db.transaction(lambda db: pool_db.finish(db, key, *record), deadline=deadline)
    if not accepted:
        raise InterruptedError("Lease lost. Discarding stale result.")


def process(key, task, series, definition, root, deadline, *, lab=False, slot=None):
    stop = Event()
    thread = Thread(target=renew, args=(stop, key, task, deadline), daemon=True)
    thread.start()
    try:
        with TemporaryDirectory(dir=root) as tmp:
            directory = Path(tmp) / "result"
            case = series["cases"][task.index]
            simulation = simulate(root, task, series, case, directory, deadline-GUARD, stop, lab=lab, slot=slot)
            if simulation is None:
                report_db.transaction(lambda db: pool_db.defer(db, key, task), deadline=deadline)
                print(f"Deferred series {task.series} x={case['x']} for a fresh worker.", flush=True)
                return False
            result, outcome, seconds = simulation
            if outcome == "timeout" and not lab:
                report_db.transaction(lambda db: pool_db.defer(db, key, task, lab_only=True),
                                      deadline=deadline)
                print(f"Hosted timeout: series {task.series} x={case['x']} now lab-only.", flush=True)
                return False
            publish(key, task, series, definition, result, outcome, seconds,
                    directory/"stdout.log", deadline)
            return True
    finally:
        stop.set()


def process_hosted(key, task, manifest, root, deadline, exclude):
    series, definitions = manifest
    row = series[task.series]
    print(f"{key} series {task.series}", flush=True)
    try:
        return process(key, task, row, definitions[row["benchmark"]], root, deadline)
    except InterruptedError as error:
        print(f"::warning::{error}", flush=True)
    except (subprocess.SubprocessError, OSError) as error:
        report_db.transaction(lambda db: pool_db.abandon(db, key, task), deadline=deadline)
        # Isolate partial fixtures and setup failures to this device and runner.
        sample = row["sample"]
        exclude.update(INFERENCE if sample in INFERENCE else [sample])
        print(f"::warning::{key} skipping {sample} after {error}", flush=True)
    return True


def worker(keys, started, slot):
    # Charge checkout, build and downloads against the same six-hour clock.
    deadline = time.monotonic() + 360*60 - (time.time()-started)
    if isinstance(keys, str):
        keys = [keys]
    with TemporaryDirectory(dir=os.environ["RUNNER_TEMP"]) as tmp:
        manifests = {}
        exclude = {}
        failed = []
        for key in keys:
            try:
                rows = workflow.pool_reference(key)["series"]
                definitions = workflow.benchmark_definitions(rows)
                (Path(tmp)/key).mkdir()
            except Exception as error:
                print(f"::warning::{key} manifest unavailable: {error}", flush=True)
                failed.append(error)
                continue
            manifests[key] = rows, definitions
            exclude[key] = set()
        count = 0
        while manifests and deadline-time.monotonic() > GUARD+MIN_START:
            now = time.monotonic()
            claimed = pool_db.claim_hosted(manifests, deadline-now-GUARD, exclude=exclude,
                                           oldest=count > 0 and (slot+count) % 8 == 0)
            if not claimed:
                break
            key, task = claimed
            # Each lease carries its own pool deadline. Keep the runner's
            # six-hour budget available for subsequent claims on either device.
            end = min(deadline, now+task.seconds_left)
            try:
                if not process_hosted(key, task, manifests[key], Path(tmp)/key, end, exclude[key]):
                    del manifests[key]  # deferred, requires a fresh worker
            except Exception as error:
                # A publication may have committed. Leave any outstanding
                # lease fenced and keep serving the other device.
                print(f"::warning::{key} unavailable: {error}", flush=True)
                failed.append(error)
                del manifests[key]
            count += 1
        if failed:
            raise ExceptionGroup("Hosted calibration failures", failed)
