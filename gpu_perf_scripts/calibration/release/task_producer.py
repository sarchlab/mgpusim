"""Submit the checked-in calibration plan to the project task source."""

import argparse
import json
import math
import os
import re
import sys

import pool_plan
import task_executor
import workflow
from task_api import BODY_LIMIT, TaskAPI, TaskAPIError, check_access, encode


def declaration(key, device, selected, version, revision):
    series = list(selected.values())
    return {
        "run": key,
        "logicalRun": key.removeprefix(f"mgpusim-{device}-"),
        "device": device.upper(),
        "total": sum(len(row["cases"]) for row in series),
        "report": workflow.report_header(version, revision, device),
        "benchmarks": workflow.benchmark_definitions(series),
        "job": {"name": key, "files": task_executor.input_files(revision)},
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


def tasks(plan, selected, revision, args):
    memory = dict(args.sample_memory)
    # Breadth-first order puts a small case from each benchmark first.
    rows = sorted(pool_plan.tasks(selected), key=lambda task: task[-1])
    for series, _, index, fingerprint, _, _, _ in rows:
        row = selected[series]
        definition = plan["benchmarks"][row["benchmark"]]
        resources = {"memoryMb": memory.get(row["sample"], args.memory_mb),
                     "diskMb": args.disk_mb, "cores": 1}
        yield {
            "task": f"{series}:{index}",
            "labOnly": False,
            "maxAttempts": 3,
            "points": reference_points(row, row["cases"][index], definition),
            "work": task_executor.work(plan["run"], revision, series, index, fingerprint, resources),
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
    plan = declaration(key, device, selected, os.environ["VERSION"], revision)
    api.post("create", plan)
    for batch in batches(key, tasks(plan, selected, revision, args)):
        api.post("submit", batch)
    summary = api.post("publish", {"run": key})
    if summary.get("run") != key or summary.get("submitted") != plan["total"] or not summary.get("published"):
        raise ValueError("Report service did not confirm the full plan")
    return summary


def status(api, key):
    summary = api.post("status", {"run": key})
    if (summary.get("run") != key or type(summary.get("remainingGeneral")) is not int
            or summary["remainingGeneral"] < 0):
        raise ValueError("Unexpected task pool status")
    return summary


def log_summary(key, row):
    counts = {k: row[k] for k in ("state", "total", "queued", "active", "succeeded", "failed", "cancelled")}
    message = f"- [{key}]({workflow.SITE_URL}{key}) " + json.dumps(counts)
    if path := os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(path, "a") as output:
            print(message, file=output)
    else:
        print(message, file=sys.stderr)


def run(api, args):
    plan = args.command == "plan"
    if plan:
        targets = ["mi300x", "mi355x"] if args.device == "both" else [args.device]
        todo = {workflow.run_key(os.environ.get("TAG"), os.environ["GITHUB_RUN_ID"], d): d for d in targets}
    else:
        keys = json.loads(os.environ["RUN_KEYS"])
        if not (isinstance(keys, list) and keys and all(
                isinstance(key, str) and re.fullmatch(r"mgpusim-mi(?:300|355)x-[A-Za-z0-9._-]+", key)
                and workflow.RUN_KEY.fullmatch(key) for key in keys)):
            raise ValueError("Invalid calibration run keys")
        todo = dict.fromkeys(keys)

    opened = []
    failed = []
    available = 0
    for key, device in todo.items():
        try:
            if plan:
                publish(api, key, device, args)
            if args.command == "cancel":
                api.post("cancel", {"run": key})
                continue
            row = status(api, key)
            log_summary(key, row)
            opened.append(key)
            if row["state"] == "running":
                available += row["remainingGeneral"]
            if args.command == "finalize" and (
                    row["state"] in ("failed", "cancelled", "draft") or row["failed"] or row["cancelled"]):
                failed.append(key)
        except (TaskAPIError, ValueError, OSError, KeyError, EOFError) as error:
            print(f"::error::{key} {args.command} failed: {error}", file=sys.stderr)
            failed.append(key)
    if plan:
        if not opened:
            raise SystemExit("No calibration pool opened.")
        if args.device != "both":
            print(f"run_key={opened[0]}")
            print(f"url={workflow.SITE_URL}{opened[0]}")
        print("failed=" + json.dumps(bool(failed)))
        print("run_keys=" + json.dumps(opened))
    elif args.command in ("cancel", "finalize"):
        if failed or (args.command == "finalize" and os.environ.get("PLAN_FAILED") == "true"):
            raise SystemExit("Incomplete calibration. See the per-device summaries.")
        return
    elif failed and not available:
        raise SystemExit("Unable to read task pool status.")
    count = min(available, workflow.MAX_PARALLEL) if args.round < args.rounds else 0
    print("slots=" + json.dumps(list(range(1, count+1))))


def sample_memory(setting):
    sample, _, value = setting.partition("=")
    if not re.fullmatch("[a-z][a-z_0-9]*", sample) or not value.isdigit() or int(value) <= 0:
        raise argparse.ArgumentTypeError("Expected sample=positive-MiB")
    return sample, int(value)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("plan", "gate", "finalize", "cancel", "worker-info"))
    parser.add_argument("--device", choices=("mi300x", "mi355x", "both"), default="mi300x")
    parser.add_argument("--rounds", type=int, choices=range(1, 9), default=8)
    parser.add_argument("--round", type=int, choices=range(9), default=0)
    parser.add_argument("--memory-mb", type=int, default=8192)
    parser.add_argument("--disk-mb", type=int, default=8192)
    parser.add_argument("--sample-memory", type=sample_memory, action="append", default=[])
    args = parser.parse_args()
    if args.memory_mb <= 0 or args.disk_mb <= 0:
        parser.error("Memory and disk requests must be positive.")
    if args.command == "worker-info":
        check_access(TaskAPI(os.environ.get("CALIBRATION_REPORT_WORKER_TOKEN")), "worker-info")
        return
    api = TaskAPI(os.environ.get("CALIBRATION_REPORT_CI_TOKEN"))
    check_access(api, "ci-info")
    run(api, args)


if __name__ == "__main__":
    main()
