"""Join one release pool from a Linux host without a GitHub runner."""
from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import signal
import subprocess
from tempfile import TemporaryDirectory
from threading import Event
import time

import lab_memory
import pool_db
import pool_worker
import report_db
import workflow


def arguments(parser):
    group = parser.add_argument_group("lab-worker")
    group.add_argument("--run-key", default=os.getenv("RUN_KEY"))
    group.add_argument("--max-concurrency", type=int, default=1)
    group.add_argument("--timeout-hours", type=int, default=24)
    group.add_argument("--poll-seconds", type=int)
    group.add_argument("--memory-reserve-gib", type=int, default=3)
    group.add_argument("--memory-high-gib", type=int, default=18)
    group.add_argument("--memory-max-gib", type=int, default=20)
    group.add_argument("--memory-swap-max-gib", type=int, default=2)
    group.add_argument("--allow-unprotected", action="store_true",
                       help="Explicitly disable cgroup protection on unsupported hosts")


def validate_checkout(args, *, allow_closed=False):
    if not args.run_key:
        raise ValueError("Supply --run-key or RUN_KEY")
    if Path.cwd() != Path(__file__).resolve().parents[3]:
        raise ValueError("Start the worker at the MGPUSim repository root")
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
    if subprocess.check_output(["git", "status", "--porcelain"]):
        raise ValueError("Use a clean checkout of the calibration revision")
    row = report_db.transaction(lambda db: db.execute(
        "SELECT revision FROM mi300x.pool WHERE run_key=%s AND (%s OR NOT closed)",
        (args.run_key, allow_closed)).fetchone())
    if row != (head,):
        raise ValueError("Expected an open calibration pool at the checked-out commit")
    return head


def validate(args):
    if min(args.max_concurrency, args.timeout_hours, args.poll_seconds) <= 0:
        raise ValueError("Concurrency, timeout and polling interval must be positive")
    if args.memory_reserve_gib < 0:
        raise ValueError("Memory reserve must be nonnegative")
    validate_checkout(args)


def capacity(args, jobs):
    free_kib = int(next(s.split()[1] for s in Path("/proc/meminfo").read_text().splitlines()
                        if s.startswith("MemAvailable:")))
    if free_kib * 1024 <= args.memory_reserve_gib * lab_memory.GIB:
        return False
    if jobs:
        # Cached fixture pages are reclaimable. Avoid stalling an idle worker at memory.high.
        current = int((jobs/"memory.current").read_text())
        stats = dict(line.split() for line in (jobs/"memory.stat").read_text().splitlines())
        if current - int(stats["inactive_file"]) >= args.memory_high_gib * lab_memory.GIB:
            return False
    return os.getloadavg()[0] < len(os.sched_getaffinity(0))


def execute(key, task, row, definition, root, deadline, slot, stop):
    kills = lab_memory.oom_count(slot)
    try:
        pool_worker.process(key, task, row, definition, root, deadline, lab=True, slot=slot)
    except InterruptedError as error:
        print(f"Lab worker lost lease: {error}", flush=True)
    except (subprocess.SubprocessError, OSError) as error:
        # Stop before releasing the token so this host cannot retry a broken setup.
        stop.set()
        if (isinstance(error, subprocess.CalledProcessError)
                and workflow.interrupted_child(error.returncode)
                and lab_memory.oom_count(slot) == kills):
            print(f"Interrupted {row['sample']}. Returning claim.", flush=True)
            report_db.transaction(lambda db: pool_db.abandon(db, key, task, refund=True))
            return
        print(f"Lab worker setup or execution failure for {row['sample']}: {error}", flush=True)
        report_db.transaction(lambda db: pool_db.abandon(db, key, task))
        raise


def run(args, jobs, stop):
    series = workflow.pool_reference(args.run_key)["series"]
    definitions = workflow.benchmark_definitions(series)
    budget = args.timeout_hours * 3600
    with TemporaryDirectory() as tmp, ThreadPoolExecutor(args.max_concurrency) as executor:
        slots = {}
        for i in range(args.max_concurrency):
            root = Path(tmp)/str(i)
            root.mkdir()
            slot = jobs/str(i) if jobs else None
            if slot:
                slot.mkdir()
            slots[root] = slot
        active = {}
        delay = args.poll_seconds
        while not stop.is_set():
            for root in list(active):
                if active[root].done():
                    active.pop(root).result()
                    delay = args.poll_seconds
            # Stagger starts to let RSS and load measurements catch up.
            if len(active) < len(slots) and capacity(args, jobs):
                task = pool_db.claim(args.run_key, budget, lab=True)
                if task and stop.is_set():
                    # A sibling failed or a drain was requested during claim().
                    report_db.transaction(lambda db: pool_db.abandon(db, args.run_key, task,
                                                                      refund=True))
                    break
                if task:
                    delay = args.poll_seconds
                    root = next(r for r in slots if r not in active)
                    row = series[task.series]
                    active[root] = executor.submit(
                        execute, args.run_key, task, row, definitions[row["benchmark"]],
                        root, time.monotonic()+budget+pool_db.GUARD, slots[root], stop)
                elif not active and drained(args.run_key):
                    return
                else:
                    delay = max(args.poll_seconds, min(120, 2 * delay))
            stop.wait(delay)
        for future in active.values():
            future.result()


def drained(key):
    counts, _ = report_db.transaction(lambda db: pool_db.summary(db, key, final=True))
    if counts["state"] == "running":
        return False
    if "exhausted" in counts:
        raise RuntimeError(f"Unfinished pool with exhausted attempts: {counts}")
    return counts["state"] == "completed"


def main(args):
    validate(args)
    os.environ["GITHUB_WORKSPACE"] = str(Path.cwd())
    jobs = None
    if args.allow_unprotected:
        print("WARNING: lab memory protection disabled", flush=True)
    else:
        jobs = lab_memory.configure(args.memory_high_gib, args.memory_max_gib,
                                    args.memory_swap_max_gib)
    stop = Event()
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, lambda *_: stop.set())
    print(f"Drain with kill -TERM {os.getpid()}", flush=True)
    run(args, jobs, stop)
