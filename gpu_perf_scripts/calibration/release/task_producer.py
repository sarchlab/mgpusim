"""Submit the checked-in calibration plan to the project task source."""

import argparse
import json
import math
import os
from pathlib import Path
import re
import sys
from urllib.parse import urlsplit

import pool_plan
import task_artifacts
import task_executor
import workflow
from task_api import BODY_LIMIT, TaskAPI, TaskAPIError, encode


def declaration(key, device, selected, version, revision, binaries):
    series = list(selected.values())
    # Job files are fetched once by SLAIM. Restrict them to the samples in
    # this device's plan, and verify all platforms before creating the pool.
    files = {**task_executor.input_files(revision), **task_artifacts.runtime_files()}
    for sample in sorted({row["sample"] for row in series}):
        for target in task_executor.TARGETS:
            name = f"{sample}-{target}.gz"
            spec = binaries[name]
            url = urlsplit(spec["url"])
            if (url.scheme != "https" or not url.hostname or url.username is not None
                    or url.query or url.fragment or not re.fullmatch("[a-f0-9]{64}", spec["sha256"])):
                raise ValueError(f"Invalid public artifact for {name}")
            files[name] = spec
    return {
        "run": key,
        "logicalRun": key.removeprefix(f"mgpusim-{device}-"),
        "device": device.upper(),
        "total": sum(len(row["cases"]) for row in series),
        "report": workflow.report_header(version, revision, device),
        "benchmarks": workflow.benchmark_definitions(series),
        "job": {"name": key, "files": files},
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
            "labOnly": True,
            "maxAttempts": 3,
            "points": reference_points(row, row["cases"][index], definition),
            "work": task_executor.work(plan["run"], revision, series, index, fingerprint,
                                       resources, row["sample"], plan["job"]["files"]),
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
    plan = declaration(key, device, selected, os.environ["VERSION"], revision, args.binaries)
    # The deployed API derives the project from the CI token. Older versions
    # omit project from the summary, so check the binding when available.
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
    message = f"- [{key}]({workflow.SITE_URL}{key}) " + json.dumps(counts)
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
        raise SystemExit("Incomplete calibration submission for " + ", ".join(failed))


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
    args.binaries = manifest["files"]
    run(TaskAPI(os.environ.pop("CALIBRATION_REPORT_CI_TOKEN", None)), args)


if __name__ == "__main__":
    main()
