"""Pack only already-ready configurations. Never reserve a series successor."""
import base64
import json
import math
from pathlib import Path
import re
import shlex
import zlib

import slaim_artifacts
import slaim_upload


def config(series, task):
    row = series[task.series]
    case = row["cases"][task.index]
    payload = dict(series=task.series, index=task.index, sample=row["sample"],
                   case=case.get("case"), args=case["args"], budget=task.seconds_left,
                   device=row.get("device", "mi300x"))
    if "wave_clock" in case:
        payload["wave_clock"] = case["wave_clock"]
    return payload


def pack(args, series, tasks, slots, *, spread=0):
    """Greedily fill a batch per executable, in database priority order."""
    groups = []
    current = {}
    for task in tasks:
        if task.cause:
            groups.append([task])
            continue
        case = config(series, task)
        sample = case["sample"]
        size = len(json.dumps(case)) + 2
        cost = task.estimate
        if not cost or not math.isfinite(cost) or cost < 0:
            cost = args.batch_seconds
        group, seconds, used = current.get(sample, ([], 0, 0))
        # Stay below Linux's per-environment-string limit even after encoding.
        if (not group or seconds + cost > args.batch_seconds
                or len(group) >= args.batch_size or used + size > 88000):
            if not slots:
                continue
            group, seconds, used = [], 0, 0
            groups.append(group)
            slots -= 1
        group.append(task)
        current[sample] = group, seconds + cost, used + size
    # On the final short page, fill idle slots before stretching a handful
    # of batches to the target. Reserve no spare queue solely by splitting.
    active = sum(not g[0].cause for g in groups)
    minimum = min(60, args.batch_seconds / 4)
    while slots and active < spread:
        # Even at the lease cap, do not split a short batch into many tiny
        # tasks. Each new half should cover at least a minute at the defaults.
        for group in sorted(groups, key=len, reverse=True):
            midpoint = len(group)//2
            if not midpoint or min(sum(t.estimate for t in half)
                                   for half in (group[:midpoint], group[midpoint:])) < minimum:
                continue
            groups.append(group[midpoint:])
            del group[midpoint:]
            active += 1
            slots -= 1
            break
        else:
            break
    return groups


def task_spec(args, digest, series, tasks, certificate=None):
    # Keep the sample visible as a distinct program in SLAIM's memory history.
    sample = series[tasks[0].series]["sample"]
    if not re.fullmatch("[A-Za-z0-9_]+", sample):
        raise ValueError("Invalid sample name")
    cases = [config(series, task) for task in tasks]
    encoded = base64.b64encode(zlib.compress(json.dumps(cases).encode())).decode()
    if len(encoded) > 120000:
        raise ValueError("Single configuration exceeds command size limit")
    env = dict(digest, SAMPLE=sample, GOMAXPROCS=str(args.cores), MGPUSIM_BATCH=encoded)
    env["MGPUSIM_DELIVERY"] = "prebuilt" if args.prebuilt_runtime else "source"
    if args.prebuilt_runtime and sample in ("smollm2_inference", "tinystories_inference"):
        env["MGPUSIM_TIER5_META"] = slaim_artifacts.tier5()
    if certificate:
        env.update(UPLOAD_URL=args.upload_url, UPLOAD_CERT=certificate)
    command = shlex.join([f"run_{sample}", args.run_key, slaim_upload.identity(tasks),
                          str(args.batch_seconds)])
    script = Path(__file__).with_name("slaim_run.sh").read_text()
    script += f'run_{sample}() {{ python3 gpu_perf_scripts/calibration/release/slaim_task.py "$@"; }}; {command}'
    spec = dict(command=script, env=env,
                resources={"memoryMb": dict(args.sample_memory).get(sample, args.memory_mb)})
    if args.prebuilt_runtime:
        # The task inherits source.tar.gz and runtime.tar from the open job.
        spec["inputs"] = {"sample.gz": sample + "-{os}_{arch}.gz"}
    return spec
