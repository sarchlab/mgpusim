"""Feed one open SLAIM job from one calibration pool, without sharing DB access."""
import argparse
import json
import math
import os
from pathlib import Path
import re
import shlex
import signal
from threading import Event, Thread
from urllib.error import HTTPError, URLError
import time
import uuid

import lab_worker
import pool_db
import pool_worker
import report_db
import slaim_api
import workflow


def memory_setting(text):
    sample, _, value = text.partition("=")
    if not sample or not value.isdigit() or int(value) < 1:
        raise argparse.ArgumentTypeError("Expected sample=positive-MiB")
    return sample, int(value)


def arguments(parser):
    group = parser.add_argument_group("slaim-worker")
    group.add_argument("--slaim-url", default=os.getenv("SLAIM_URL", "https://slaim.huscarl.space"))
    group.add_argument("--label", default="mgpusim", help="Required Linux machine label")
    group.add_argument("--queue-depth", type=int, default=16, help="Spare tasks beyond free slots")
    group.add_argument("--max-in-flight", type=int, default=128, help="Total lease cap")
    group.add_argument("--cores", type=int, default=1)
    group.add_argument("--memory-mb", type=int, default=4096)
    group.add_argument("--sample-memory", type=memory_setting, action="append", default=[],
                       metavar="SAMPLE=MB", help="Override the memory request for one sample")
    group.add_argument("--disk-mb", type=int, default=2048)
    group.add_argument("--priority", type=int, default=0)
    group.add_argument("--state-dir", type=Path, default=Path.home()/".local/state/mgpusim")


def capacity(machines, args, samples):
    """Estimate free slots. SLAIM makes the actual placement decisions."""
    ready = [m for m in machines if m["status"] == "ready" and not m["draining"]
             and m["os"] == "linux" and args.label in m["labels"]
             and m["capacity"]["cores"] >= args.cores
             and (m["freeDiskMb"] or 0) >= args.disk_mb]
    largest = max((m["capacity"]["memoryMb"] for m in ready), default=0)
    memory = dict(args.sample_memory)
    exclude = {s for s in samples if memory.get(s, args.memory_mb) > largest}
    if not samples - exclude:
        return 0, exclude
    smallest = min(memory.get(s, args.memory_mb) for s in samples - exclude)
    free = sum(max(0, min((m["capacity"]["cores"] - m["usedCores"]) // args.cores,
                          (m["capacity"]["memoryMb"] - m["scheduledMemoryMb"]) // smallest))
               for m in ready)
    return int(free) + args.queue_depth, exclude


def task_spec(args, digest, series, task):
    # Keep the sample visible as a distinct program in SLAIM's memory history.
    sample = series["sample"]
    case = series["cases"][task.index]
    if not re.fullmatch("[A-Za-z0-9_]+", sample):
        raise ValueError("Invalid sample name")
    script = Path(__file__).with_name("slaim_run.sh").read_text()
    command = shlex.join([f"run_{sample}", args.run_key, str(task.series), str(task.index),
                          str(task.seconds_left)])
    script += f'run_{sample}() {{ python3 gpu_perf_scripts/calibration/release/slaim_task.py "$@"; }}; {command}'
    config = {"sample": sample, "case": case.get("case"), "args": case["args"],
              "device": series.get("device", "mi300x")}
    env = {"SOURCE_SHA": digest, "GOMAXPROCS": str(args.cores),
           "MGPUSIM_CASE": json.dumps(config, separators=(",", ":"))}
    return dict(command=script, env=env,
                resources={"memoryMb": dict(args.sample_memory).get(sample, args.memory_mb)})


def unpack(payload, key, task):
    if (payload["run"], payload["series"], payload["index"]) != (key, task.series, task.index):
        raise ValueError("SLAIM output belongs to another configuration")
    seconds, result = payload["seconds"], payload["result"]
    status = result["status"]
    if type(seconds) not in (int, float) or not math.isfinite(seconds) or seconds < 0:
        raise ValueError("Invalid execution time")
    if status == "timeout":
        if seconds < task.seconds_left:
            raise ValueError("Early exit cannot prune larger configurations")
        result = {"status": "failed", "reason": f"Full configuration timed out after {task.seconds_left}s."}
    elif status not in ("complete", "failed", "verification_failed"):
        raise ValueError("Invalid simulation result")
    if status != "complete" and not isinstance(result.get("reason"), str):
        raise ValueError("Missing failure reason")
    launches = result.get("launches", [])
    if not isinstance(launches, list) or (status == "complete" and not launches):
        raise ValueError("Missing dispatch trace")
    # Keep a malformed node response out of the demangler and report writer.
    for row in launches:
        if (not isinstance(row, list) or len(row) != 8
                or not isinstance(row[0], str) or not row[0].isprintable() or not row[0]
                or any(type(n) is not int for n in row[1:7])
                or type(row[-1]) not in (int, float) or not math.isfinite(row[-1])):
            raise ValueError("Invalid dispatch trace")
    return result, status, seconds


def transaction(operation):
    return report_db.transaction(operation, deadline=time.monotonic()+180)


def temporary_db_error(error):
    return isinstance(error, TimeoutError) or (
        isinstance(error, report_db.psycopg.Error) and report_db.retryable(error))


class Dispatcher:
    def __init__(self, args, api, series):
        self.args, self.api, self.series = args, api, series
        self.key = args.run_key
        self.definitions = workflow.benchmark_definitions(series)
        self.samples = {s["sample"] for s in series}
        self.active = {}  # SLAIM task index -> private database lease
        self.unavailable = {}  # task index -> first failed result download
        self.pending = []  # not acknowledged by SLAIM yet
        self.skips = []  # marked by an earlier timeout, no compute needed
        self.path = self.digest = None
        self.stop = Event()
        self.heartbeat_error = None
        self.journal = args.state_dir / (self.key + ".json")

    def save(self):
        # Store the claim before POST. Replaying an unacknowledged batch is safe.
        tmp = self.journal.with_suffix(".tmp")
        with open(tmp, "w", opener=lambda path, flags: os.open(path, flags, 0o600)) as stream:
            json.dump(dict(url=self.api.base, path=self.path, digest=self.digest,
                           active=self.active, pending=self.pending, skips=self.skips), stream, default=str)
        tmp.replace(self.journal)

    def restore(self):
        def task(row):
            return pool_db.Task(*row)._replace(token=uuid.UUID(row[3]))
        data = json.loads(self.journal.read_text())
        if data["url"] != self.api.base or not re.fullmatch("jobs/[0-9]+", data["path"]):
            raise ValueError("Unexpected SLAIM endpoint in dispatcher state")
        self.path, self.digest = data["path"], data["digest"]
        if self.api.request(self.path)["name"] != self.key:
            raise ValueError("SLAIM job does not match pool")
        self.active = {int(i): task(row) for i, row in data["active"].items()}
        self.pending = [task(row) for row in data["pending"]]
        self.skips = [task(row) for row in data["skips"]]

    def leases(self):
        return [*self.active.values(), *self.pending, *self.skips]

    def heartbeat(self):
        while not self.stop.wait(60):
            tokens = [t.token for t in self.leases()]
            if tokens:
                try:
                    transaction(lambda db: pool_db.renew_batch(db, self.key, tokens))
                except Exception as error:
                    if temporary_db_error(error):
                        print("Database unavailable, retrying at next heartbeat", flush=True)
                        continue
                    # Propagate fatal errors to the main thread.
                    self.heartbeat_error = error
                    self.stop.set()
                    return

    def submit(self):
        while self.skips:
            task = self.skips[-1]
            self.publish(task, {"status": "unsupported", "reason": task.cause}, "skipped", 0)
            self.skips.pop()
        if not self.pending:
            self.save()
            return
        tasks = [task_spec(self.args, self.digest, self.series[t.series], t)
                 for t in self.pending]
        # Never put a lease token in the remote command, batch ID or environment.
        try:
            batch = self.api.request(self.path + "/tasks", {
                "batchId": str(uuid.uuid5(uuid.NAMESPACE_URL, str(self.pending[0].token))),
                "tasks": tasks,
            })["batch"]
        except HTTPError as error:
            # An acknowledged batch replays even after /close. Only return a
            # refused append when the job really stopped accepting new tasks.
            if error.code != 409 or self.api.request(self.path)["acceptsTasks"]:
                raise
            self.refund(self.pending)
            self.pending = []
            self.save()
            return
        if batch["count"] != len(tasks):
            raise RuntimeError("Wrong SLAIM batch size")
        self.active.update(enumerate(self.pending, batch["firstIndex"]))
        self.pending = []
        self.save()

    def publish(self, task, result, outcome, seconds):
        row = self.series[task.series]
        pool_worker.publish(self.key, task, row, self.definitions[row["benchmark"]],
                            result, outcome, seconds, Path(os.devnull), time.monotonic()+180)

    def collect(self, owned, excluded):
        rows = self.api.tasks(self.path, self.active)
        waiting = 0
        for idx, remote in rows.items():
            task, state = self.active[idx], remote["state"]
            if task.token not in owned:
                # A previous process may have committed just before a crash, or
                # a new worker may now hold this configuration. Never touch its lease.
                if state in ("pending", "lost", "running"):
                    self.api.request(f"tasks/{remote['id']}/cancel", {})
                del self.active[idx]
                self.unavailable.pop(idx, None)
                continue
            if state in ("pending", "lost") and self.series[task.series]["sample"] in excluded:
                # Do not reserve work indefinitely after the last matching node leaves.
                # A task that finished in the meantime must still be collected.
                state = self.api.request(f"tasks/{remote['id']}/cancel", {})["state"]
            if state in ("pending", "lost", "running"):
                waiting += state != "running"
                continue
            if state == "succeeded":
                try:
                    output = self.api.request(f"tasks/{remote['id']}/files/result.json", retry=False)
                    result = unpack(output, self.key, task)
                except URLError as error:
                    code = getattr(error, "code", None)
                    if code is not None and code < 500 and code not in (404, 429):
                        raise
                    # Outputs remain on the worker. Allow a temporarily
                    # unreachable node to recover without blocking its peers.
                    now = time.monotonic()
                    if code != 404 and now - self.unavailable.setdefault(idx, now) < 15 * 60:
                        continue
                    print(f"SLAIM task {remote['id']} result unavailable, returning claim", flush=True)
                    transaction(lambda db: pool_db.abandon(db, self.key, task))
                except (KeyError, ValueError, TypeError, OverflowError) as error:
                    print(f"SLAIM task {remote['id']} invalid output: {error}", flush=True)
                    transaction(lambda db: pool_db.abandon(db, self.key, task))
                else:
                    self.publish(task, *result)
            elif state in ("failed", "cancelled"):
                print(f"SLAIM task {remote['id']} {state}, returning its claim", flush=True)
                transaction(lambda db: pool_db.abandon(db, self.key, task, refund=state == "cancelled"))
            else:
                raise ValueError("Unknown SLAIM task state")
            del self.active[idx]
            self.unavailable.pop(idx, None)
        if len(rows) != len(self.active):
            self.save()
        return waiting

    def tick(self):
        if not transaction(lambda db: pool_db.pool_revision(db, self.key)):
            print("Calibration pool closed.", flush=True)
            return False
        tokens = [t.token for t in self.leases()]
        owned = transaction(lambda db: pool_db.renew_batch(db, self.key, tokens)) if tokens else set()
        if any(t.token not in owned for t in self.pending):
            # The ambiguous POST may already have started tasks. Cancel its job
            # before releasing any claims, never replay an expired batch.
            raise InterruptedError("Unacknowledged batch lost its lease")
        self.skips = [t for t in self.skips if t.token in owned]
        accepting = True
        if self.path:
            job = self.api.request(self.path)
            if job["cancelled"]:
                return False
            accepting = job["acceptsTasks"]
            if self.pending or self.skips:
                self.submit()
        target, exclude = capacity(self.api.request("machines"), self.args, self.samples)
        waiting = self.collect(owned, exclude) if self.active else 0
        count = min(self.args.max_in_flight-len(self.active), target-waiting)
        if accepting and count > 0 and not self.stop.is_set():
            if not self.path:
                self.path, self.digest = self.api.start(self.key, self.revision, self.args)
                self.save()
            claims = pool_db.claim_batch(self.key, self.args.timeout_hours*3600, count,
                                         lab=True, exclude=exclude, retry_limit=180)
            self.pending = [t for t in claims if not t.cause]
            self.skips = [t for t in claims if t.cause]
            if claims:
                self.save()
                self.submit()
            print(f"{self.key}: {len(self.active)} outstanding, {len(claims)} newly claimed", flush=True)
        if not self.active:
            return not lab_worker.drained(self.key) and accepting
        return True

    def refund(self, tasks):
        transaction(lambda db: pool_db.abandon_batch(db, self.key, tasks, refund=True))

    def cleanup(self):
        if self.path:
            outstanding = self.leases()
            if outstanding:
                # Cancel first. If SLAIM is unreachable keep the journal for recovery.
                self.api.request(self.path + "/cancel", {})
                self.refund(outstanding)
            else:
                self.api.request(self.path + "/close", {})
            self.journal.unlink(missing_ok=True)

    def run(self, revision):
        self.revision = revision
        if self.journal.exists():
            self.restore()
        thread = Thread(target=self.heartbeat, daemon=True)
        thread.start()
        try:
            while not self.stop.is_set():
                try:
                    if not self.tick():
                        break
                except HTTPError as error:
                    if error.code < 500 and error.code != 429:
                        raise
                    print(f"SLAIM temporarily unavailable (HTTP {error.code}), retrying", flush=True)
                except URLError:
                    print("SLAIM connection unavailable, retrying", flush=True)
                except (report_db.psycopg.Error, TimeoutError) as error:
                    if not temporary_db_error(error):
                        raise
                    # The next tick fences every token before using its result.
                    print("Database unavailable, retrying at next poll", flush=True)
                self.stop.wait(self.args.poll_seconds)
        finally:
            self.stop.set()
            self.cleanup()
            thread.join(timeout=2)
        if self.heartbeat_error is not None:
            raise self.heartbeat_error


def main(args):
    import fcntl
    if not workflow.RUN_KEY.fullmatch(args.run_key or ""):
        raise ValueError("Supply a valid --run-key or RUN_KEY")
    if (min(args.timeout_hours, args.queue_depth, args.max_in_flight, args.cores,
            args.memory_mb, args.disk_mb) <= 0 or not 30 <= args.poll_seconds <= 300
            or not -100 <= args.priority <= 100 or not args.label):
        raise ValueError("Require positive limits, a label, poll 30–300 s and priority -100 to 100")
    api = slaim_api.Client(args.slaim_url)
    series = workflow.pool_reference(args.run_key)["series"]
    dispatcher = Dispatcher(args, api, series)
    unknown = dict(args.sample_memory).keys() - dispatcher.samples
    if unknown:
        raise ValueError(f"Unknown sample memory override: {unknown}")
    args.state_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    with dispatcher.journal.with_suffix(".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        # A controller that died before the pool closed must still be able
        # to cancel its stranded job. tick() checks closure before claiming.
        revision = lab_worker.validate_checkout(args, allow_closed=dispatcher.journal.exists())
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            signal.signal(sig, lambda *_: dispatcher.stop.set())
        dispatcher.run(revision)
