"""Claim project tasks for this GitHub workflow and run the checked-out simulator."""
import argparse
import base64
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
from tempfile import TemporaryDirectory
import time

import task_executor as executor
import workflow
from task_api import TaskAPI, TaskAPIError, check_access


LEASE = 2700
RENEW = 5 * 60
GUARD = 5 * 60
PUBLIC_ENV = ("PATH", "HOME", "TMPDIR", "LANG", "LD_LIBRARY_PATH")
FIELDS = {"MGPU_REVISION", "MGPU_RUN_KEY", "MGPU_SERIES", "MGPU_INDEX", "MGPU_FINGERPRINT", "SOURCE_SHA"}


def checkout():
    """Trust the workflow context, never a revision supplied by a lease."""
    revision = os.environ["GITHUB_SHA"]
    executor.source_url(revision)
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=executor.ROOT, text=True,
                                   env={k: os.environ[k] for k in PUBLIC_ENV if k in os.environ})
    if head.strip() != revision:
        raise ValueError("Checkout does not match this workflow")
    keys = json.loads(os.environ["RUN_KEYS"])
    allowed = {workflow.run_key(os.environ.get("TAG"), os.environ["GITHUB_RUN_ID"], device)
               for device in ("mi300x", "mi355x")}
    if not isinstance(keys, list) or not keys or not set(keys) <= allowed or len(set(keys)) != len(keys):
        raise ValueError("Unexpected workflow run keys")
    return keys, revision


def validate(run, jobs, keys, revision):
    job = jobs[run["job"]]
    env = run["env"]
    if (set(env) != FIELDS or env["MGPU_REVISION"] != revision or env["MGPU_RUN_KEY"] not in keys
            or job["name"] != env["MGPU_RUN_KEY"] or job.get("constraints")
            or run["command"] != executor.COMMAND or run["inputs"] != executor.INPUTS
            or run["results"] != ["result.json"]
            or not all(re.fullmatch("[0-9]{1,9}", env[k]) for k in ("MGPU_SERIES", "MGPU_INDEX"))
            or not all(re.fullmatch("[a-f0-9]{64}", env[k]) for k in ("MGPU_FINGERPRINT", "SOURCE_SHA"))
            or job["files"] != {"source.tar.gz": {"url": executor.source_url(revision),
                                                   "sha256": env["SOURCE_SHA"]}}):
        raise ValueError("Unrecognized calibration task")
    return {**{k: os.environ[k] for k in PUBLIC_ENV if k in os.environ}, **env}


def supervise(process, api, attempt, deadline):
    """Return None on timeout. A lost attempt may no longer publish a result."""
    try:
        while (remaining := deadline - time.monotonic()) > 0:
            try:
                return process.wait(timeout=min(RENEW, remaining))
            except subprocess.TimeoutExpired:
                if time.monotonic() >= deadline:
                    break
                reply = api.post("renew", {"leaseSeconds": LEASE,
                                           "runs": [{"id": attempt, "state": "running"}]})
                if reply["gone"] != []:
                    raise InterruptedError("Lease lost")
    finally:
        if process.returncode is None:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait()


def execute(api, attempt, env, cache, directory, deadline, report):
    output = directory / "result.json"
    # No claimed shell string, command-line option, path or extra variable
    # reaches the runner. The child resolves only pinned reference coordinates.
    cmd = [sys.executable, "-B", "-s", executor.HERE/"task_executor.py", cache, output]
    with (directory/"log").open("w+b") as log:
        with subprocess.Popen(cmd, cwd=executor.ROOT, env=env, start_new_session=True,
                              stdout=log, stderr=subprocess.STDOUT) as process:
            code = supervise(process, api, attempt, deadline)
        report["exitCode"] = code
        if code is None:
            report.update(labOnly=True, error="GitHub budget exhausted. Continue on a lab worker.")
        elif code:
            log.seek(max(0, log.tell()-800))
            report["error"] = log.read().decode(errors="replace").strip() or "Simulator failed"
        else:
            body = output.read_bytes()
            if len(body) > 4*1024*1024:
                raise ValueError("Result exceeds the task protocol limit")
            report.update(outcome="succeeded", files={"result.json": base64.b64encode(body).decode()},
                          missing={}, error=None)
        peak = directory / "peak"
        if peak.exists():
            report["peakMemoryMb"] = int(peak.read_text())


def process(api, response, keys, revision, cache, deadline, slot):
    run, = response["runs"]
    attempt = run["id"]
    report = dict(id=attempt, outcome="failed", exitCode=None, error="Execution failed",
                  startedAt=int(time.time()*1000), peakMemoryMb=None, files={},
                  machine=f"github-{slot}", missing={"result.json": "No validated result"},
                  url="https://github.com/sarchlab/mgpusim/actions/runs/" + os.environ["GITHUB_RUN_ID"])
    try:
        env = validate(run, response["jobs"], keys, revision)
    except (KeyError, TypeError, ValueError):
        report.update(outcome="refused", error="Rejected foreign or malformed calibration request")
    else:
        print(env["MGPU_RUN_KEY"], env["MGPU_SERIES"], env["MGPU_INDEX"], flush=True)
        try:
            with TemporaryDirectory(dir=cache) as tmp:
                execute(api, attempt, env, cache, Path(tmp), deadline, report)
        except InterruptedError:
            print("Lease lost. Discarded result.", flush=True)
            return
        except (OSError, ValueError, subprocess.SubprocessError) as exc:
            report["error"] = f"Local execution error ({type(exc).__name__})"
    report["finishedAt"] = int(time.time()*1000)
    try:
        api.post("report", report)
    except TaskAPIError as exc:
        if exc.status not in (409, 410):
            raise
        print("Attempt already closed.", flush=True)


def worker(api, started, slot):
    keys, revision = checkout()
    check_access(api, "worker-info")
    deadline = time.monotonic() + 360*60 - (time.time()-started) - GUARD
    with TemporaryDirectory(dir=os.environ["RUNNER_TEMP"]) as tmp:
        while deadline-time.monotonic() > 60:
            response = api.post("claim", {"max": 1, "leaseSeconds": LEASE, "runKeys": keys})
            if response["runs"] == []:
                return
            process(api, response, keys, revision, Path(tmp), deadline, slot)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--started", type=int, required=True)
    parser.add_argument("--slot", type=int, required=True)
    args = parser.parse_args()
    worker(TaskAPI(os.environ.pop("CALIBRATION_REPORT_WORKER_TOKEN")), args.started, args.slot)
