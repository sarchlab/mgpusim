"""Submit the checked-in calibration plan to the project task source."""

import argparse
import json
import math
import os
from pathlib import Path
import re
import sys

import pool_plan
import task_artifacts
import task_executor
import workflow
from task_api import BODY_LIMIT, TaskAPI, TaskAPIError, encode, report_site


LONG_HOURS = 24
LONG_TASKS = (f"Tasks with an estimate above {LONG_HOURS} hours must run on machines outside Slurm, "
              "where no time limit ends them.")
# Simulation hours per millisecond of hardware kernel time, from the v5.8.3 and
# v5.8.4 runs. Only benchmarks with configurations that can take over a day.
HOURS_PER_MS = {
    "altis_cfd": 10,
    "dsl_attention_backward": 3,
    "dsl_fp8_gemm": 11,
    "dsl_gemm": 7.5,
    "parboil_lbm": 7,
    "parboil_stencil": 11,
    "polybench_2mm": 9,
    "polybench_3mm": 8.5,
    "polybench_correlation": 6.5,
    "polybench_jacobi2d": 7.5,
    "rodinia_gaussian": 2.6,
    "rodinia_hotspot": 8.5,
    "rodinia_lud": 3.2,
    "shoc_spmv": 2.6,
    "smollm2_inference": 0.8,
    "tango_binomial_options": 4.7,
    "tinystories_inference": 2.6,
}


def declaration(key, device, selected, version, revision, artifacts):
    series = list(selected.values())
    files = task_artifacts.select_files({row["sample"] for row in series}, artifacts)
    return {
        "run": key,
        "logicalRun": key.removeprefix(f"mgpusim-{device}-"),
        "device": device.upper(),
        "total": sum(len(row["cases"]) for row in series),
        "report": workflow.report_header(version, revision, device),
        "benchmarks": workflow.benchmark_definitions(series),
        "job": {"name": key, "files": files, "intent": LONG_TASKS},
    }


def reference_points(row, case, definition):
    # Reuse the report writer's exact grouping, dispatch order, symbol
    # shortening and absent-parameter filling. Workers can only fill mgpusim.
    fixed = [k for k in definition["params"] if k != definition["scaling_param"]]
    points = workflow.case_points(row, case, {"status": "queued", "reason": "Queued"}, non_scaling=fixed)
    device = row.get("device", "mi300x")
    for p in points:
        measured = p["values"][device]
        if measured is None or not math.isfinite(measured):
            raise ValueError(f"{row['benchmark']} x={case['x']} has no hardware measurement")
        p.pop("statuses")
    return points


def estimate(benchmark, points, device):
    """Say how long a task takes only if that decides where it can run."""
    milliseconds = sum(p["values"][device] for p in points) / 1e6
    hours = HOURS_PER_MS.get(benchmark, 0) * milliseconds
    return {"estimateMinutes": round(hours * 60)} if hours > LONG_HOURS else {}


def tasks(plan, selected, revision, args):
    memory = dict(args.sample_memory)
    # Breadth-first order puts a small case from each benchmark first.
    rows = sorted(pool_plan.tasks(selected), key=lambda task: task[-1])
    for series, _, index, fingerprint, _, _, _ in rows:
        row = selected[series]
        definition = plan["benchmarks"][row["benchmark"]]
        resources = {"memoryMb": memory.get(row["sample"], args.memory_mb),
                     "diskMb": args.disk_mb, "cores": 1}
        points = reference_points(row, row["cases"][index], definition)
        work = task_executor.work(plan["run"], revision, series, index, fingerprint,
                                  resources, row["sample"], plan["job"]["files"])
        yield {
            "task": f"{series}:{index}",
            "maxAttempts": 3,
            "points": points,
            "work": work | estimate(row["benchmark"], points, row.get("device", "mi300x")),
        }


def batches(key, items):
    """Bound the actual UTF-8 request, never splitting one configuration."""
    overhead = len(encode({"run": key, "tasks": []}))
    # Keep transport overhead low, including JSON escaping in a function
    # invocation. A single larger configuration can use the full API limit.
    target = min(BODY_LIMIT, 4_000_000)
    size = overhead
    batch = []
    for item in items:
        length = len(encode(item))
        if length + overhead > BODY_LIMIT:
            raise ValueError(f"Task {item['task']} is too large for a single submission")
        if batch and (len(batch) == 1000 or size + length + 1 > target):
            yield {"run": key, "tasks": batch}
            batch = []
            size = overhead
        size += length + bool(batch)
        batch.append(item)
    if batch:
        yield {"run": key, "tasks": batch}


def publish(api, key, device, args):
    revision = os.environ["GITHUB_SHA"]
    if not re.fullmatch("[0-9a-f]{40}", revision):
        raise ValueError("Expected a pinned commit SHA")
    selected = pool_plan.select(workflow.pool_reference(key), os.environ.get("BENCHMARK"))
    plan = declaration(key, device, selected, os.environ["VERSION"], revision, args.artifacts)
    if os.environ.get("GITHUB_EVENT_NAME") == "release":
        plan["job"]["intent"] = (
            "This is an automated release calibration. Run at the lowest priority using spare capacity. " + LONG_TASKS
        )
    # The API derives the project from the token. Current summaries omit
    # the project, so check the binding when available.
    draft = api.post("create", plan)
    if draft.get("run") != key or ("project" in draft and draft["project"] != "mgpusim"):
        raise ValueError("Unexpected calibration project or run")
    for batch in batches(key, tasks(plan, selected, revision, args)):
        api.post("submit", batch)
    summary = api.post("publish", {"run": key})
    if summary.get("run") != key or summary.get("submitted") != plan["total"] or not summary.get("published"):
        raise ValueError("Report service did not confirm the full plan")
    return summary


def log_summary(key, row):
    counts = {k: row[k] for k in ("state", "total", "queued", "active", "succeeded", "failed", "cancelled")}
    message = f"- [{key}]({report_site()}/?run={key}) " + json.dumps(counts)
    print(message)
    if path := os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(path, "a") as output:
            print(message, file=output)


def run(api, args):
    devices = ["mi300x", "mi355x"] if args.device == "both" else [args.device]
    failed = []
    for device in devices:
        key = workflow.run_key(os.environ.get("TAG"), os.environ["GITHUB_RUN_ID"], device)
        try:
            row = publish(api, key, device, args)
            log_summary(key, row)
            if row["state"] not in ("running", "paused", "completed") or row["failed"] or row["cancelled"]:
                failed.append(key)
        except (TaskAPIError, ValueError, OSError, KeyError, EOFError) as error:
            print(f"::error::{key} submission failed: {error}", file=sys.stderr)
            failed.append(key)
    if failed:
        raise SystemExit("Calibration submission or pool check failed for " + ", ".join(failed))


def sample_memory(setting):
    sample, _, value = setting.partition("=")
    if not re.fullmatch("[a-z][a-z_0-9]*", sample) or not value.isdigit() or int(value) <= 0:
        raise argparse.ArgumentTypeError("Expected sample=positive-MiB")
    return sample, int(value)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("plan",))
    parser.add_argument("--device", choices=("mi300x", "mi355x", "both"), default="mi300x")
    parser.add_argument("--manifest", type=Path, required=True)
    parser.add_argument("--memory-mb", type=int, default=8192)
    parser.add_argument("--disk-mb", type=int, default=8192)
    parser.add_argument("--sample-memory", type=sample_memory, action="append", default=[])
    args = parser.parse_args()
    if args.memory_mb <= 0 or args.disk_mb <= 0:
        parser.error("Memory and disk requests must be positive.")
    manifest = json.loads(args.manifest.read_text())
    if manifest["revision"] != os.environ["GITHUB_SHA"]:
        parser.error("Compiled samples do not match the calibration commit.")
    args.artifacts = manifest["files"]
    api = TaskAPI(os.environ.pop("CALIBRATION_REPORT_PROJECT_TOKEN", None), report_site() + "/api/tasks")
    run(api, args)


if __name__ == "__main__":
    main()
