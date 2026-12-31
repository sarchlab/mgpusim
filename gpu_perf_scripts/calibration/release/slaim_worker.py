"""Feed one open SLAIM job from one calibration pool, without sharing DB access."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import math
import os
from pathlib import Path
import re
import signal
from threading import Event, Thread
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
import time
import uuid

import lab_worker
import pool_db
import pool_worker
import report_db
import slaim_api
import slaim_artifacts
import slaim_batch
import slaim_upload
import workflow

# Unacknowledged appends must replay the same command, environment and inputs.
JOURNAL_LAYOUT = "native-inputs-v1"


def memory_setting(text):
    sample, _, value = text.partition("=")
    if not sample or not value.isdigit() or int(value) < 1:
        raise argparse.ArgumentTypeError("Expected sample=positive-MiB")
    return sample, int(value)


def arguments(parser):
    group = parser.add_argument_group("slaim-worker")
    group.add_argument("--slaim-url", default=os.getenv("SLAIM_URL", "https://slaim.huscarl.space"))
    group.add_argument("--label", default="", help="Optional required worker label")
    group.add_argument("--simulation-root", type=Path)
    group.add_argument("--prebuilt-runtime", type=Path, nargs=2, metavar=("ARM64_TAR", "X86_64_TAR"),
                       help="Linux Python and wheels archives, required with --macos-runtime")
    group.add_argument("--macos-runtime", type=Path, nargs=2, metavar=("ARM64_TAR", "X86_64_TAR"),
                       help="macOS Python and wheels archives, required with --prebuilt-runtime")
    group.add_argument("--upload-url", help="Private HTTPS listener, e.g. https://10.0.0.1:8443")
    group.add_argument("--upload-cert", type=Path)
    group.add_argument("--upload-key", type=Path)
    group.add_argument("--batch-seconds", type=int, default=600)
    group.add_argument("--batch-size", type=int, default=512, help="Configurations per SLAIM task")
    group.add_argument("--collectors", type=int, default=6, help="Concurrent result harvests")
    group.add_argument("--queue-depth", type=int, default=16,
                       help="Global queue target in tasks (spares beyond free slots on legacy heads)")
    group.add_argument("--max-in-flight", type=int, default=128, help="Total lease cap")
    group.add_argument("--cores", type=int, default=1)
    group.add_argument("--memory-mb", type=int, default=4096)
    group.add_argument("--sample-memory", type=memory_setting, action="append", default=[],
                       metavar="SAMPLE=MB", help="Override the memory request for one sample")
    group.add_argument("--disk-mb", type=int, default=2048)
    group.add_argument("--priority", type=int, default=0)
    group.add_argument("--state-dir", type=Path, default=Path.home()/".local/state/mgpusim")


def free_slots(machines, args, samples):
    """Estimate free slots. SLAIM makes the actual placement decisions."""
    ready = [m for m in machines if m["status"] == "ready" and not m["draining"]
             and m.get("os") in ("linux", "macos") and m.get("arch") in ("arm64", "x86_64")
             and (not args.label or args.label in m["labels"])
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
    return int(free), exclude


def queue_mode(api, job):
    # On a two-level head this status and /info.agentEnabled come from
    # policy.enabled. Older heads schedule directly and lack this endpoint.
    try:
        status = api.request("agent/status")
    except HTTPError as error:
        if error.code != 404:
            raise
        error.close()
        return "legacy"
    enabled = status["enabled"]
    if not enabled or status.get("failing") or job.get("awaitingReply"):
        state = "waiting for placement, new claims paused" if not enabled else "placement status"
        print(f"SLAIM {state}: agentEnabled={enabled}, failing={bool(status.get('failing'))}, "
              f"sessionId={job.get('sessionId')}, awaitingReply={job.get('awaitingReply')}", flush=True)
    return "global" if enabled else "paused"


def unpack(payload, key, task):
    if (type(payload["series"]) is not int or type(payload["index"]) is not int or
            (payload["run"], payload["series"], payload["index"]) != (key, task.series, task.index)):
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
                or type(row[-1]) not in (int, float) or not math.isfinite(row[-1]) or row[-1] < 0):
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
        self.active = {}  # SLAIM task index -> ordered list of private leases
        self.binaries = {}
        self.restored = False
        self.inbox = slaim_upload.Inbox(args, api)
        self.executor = None
        self.harvesting = {}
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
            json.dump(dict(layout=JOURNAL_LAYOUT, revision=self.revision, label=self.args.label,
                           url=self.api.base, path=self.path, digest=self.digest,
                           active=self.active, pending=self.pending, skips=self.skips,
                           binaries=self.binaries), stream, default=str)
        tmp.replace(self.journal)

    def read_journal(self):
        data = json.loads(self.journal.read_text())
        if data.get("layout") != JOURNAL_LAYOUT:
            raise ValueError("Incompatible SLAIM journal. Resume with the original dispatcher.")
        return data

    def restore(self):
        def task(row):
            return pool_db.Task(*row)._replace(token=uuid.UUID(row[3]))
        data = self.read_journal()
        if data["url"] != self.api.base or not re.fullmatch("jobs/[0-9]+", data["path"]):
            raise ValueError("Unexpected SLAIM endpoint in dispatcher state")
        if data["revision"] != self.revision or data["label"] != self.args.label:
            raise ValueError("Resume with the same simulator revision and worker label")
        runtimes = slaim_artifacts.runtimes(self.args)
        expected = {"SOURCE_SHA": data["digest"]["SOURCE_SHA"]}
        for target, runtime in runtimes.items():
            expected[f"TOOL_SHA_{target.upper()}"] = hashlib.sha256(runtime.read_bytes()).hexdigest()
        if data["digest"] != expected or not re.fullmatch("[0-9a-f]{64}", expected["SOURCE_SHA"]):
            raise ValueError("Resume with the same delivery mode and runtime archives")
        keys = {f"BIN_SHA_{target.upper()}" for target in runtimes}
        for sample, binaries in data["binaries"].items():
            if (not keys or sample not in self.samples or not isinstance(binaries, dict) or binaries.keys() != keys
                    or not all(re.fullmatch("[0-9a-f]{64}", sha) for sha in binaries.values())):
                raise ValueError("Invalid SLAIM executable digests in dispatcher state")
        self.path, self.digest = data["path"], data["digest"]
        if self.api.request(self.path)["name"] != self.key:
            raise ValueError("SLAIM job does not match pool")
        self.binaries = data["binaries"]
        self.active = {int(i): list(map(task, rows)) for i, rows in data["active"].items()}
        self.pending = [list(map(task, rows)) for rows in data["pending"]]
        self.inbox.job = self.path
        self.inbox.expected.update(map(slaim_upload.identity, self.active.values()))
        self.skips = [task(row) for row in data["skips"]]
        self.restored = True

    def leases(self):
        batches = [*self.active.values(), *self.pending]
        return [task for group in batches for task in group] + self.skips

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
        if self.skips:
            self.publish((t, ({"status": "unsupported", "reason": t.cause}, "skipped", 0))
                         for t in self.skips)
            self.skips = []
        if not self.pending:
            self.save()
            return
        tasks = []
        for group in self.pending:
            digest = dict(self.digest)
            if self.args.prebuilt_runtime:
                sample = self.series[group[0].series]["sample"]
                if sample not in self.binaries:
                    binaries = {}
                    for target in slaim_artifacts.TARGETS:
                        print(f"Building {target} sample {sample}", flush=True)
                        data = slaim_artifacts.build(self.args, self.revision, sample, target)
                        binaries[f"BIN_SHA_{target.upper()}"] = slaim_artifacts.send(
                            self.api, self.path, f"{sample}-{target}.gz", data)
                    self.binaries[sample] = binaries
                    # An ambiguous append must reuse the exact binaries already uploaded.
                    self.save()
                digest.update(self.binaries[sample])
            self.inbox.expected.add(slaim_upload.identity(group))
            tasks.append(slaim_batch.task_spec(self.args, digest, self.series, group, self.inbox.certificate))
        # Never put a lease token in the remote command, batch ID or environment.
        try:
            batch = self.api.request(self.path + "/tasks", {
                "batchId": slaim_upload.identity(self.pending[0]),
                "tasks": tasks,
            })["batch"]
        except HTTPError as error:
            # An acknowledged batch replays even after /close. Only return a
            # refused append when the job really stopped accepting new tasks.
            if error.code != 409 or self.api.request(self.path)["acceptsTasks"]:
                raise
            self.refund([t for group in self.pending for t in group])
            for group in self.pending:
                self.inbox.forget(group)
            self.pending = []
            self.save()
            return
        if batch["count"] != len(tasks):
            raise RuntimeError("Wrong SLAIM batch size")
        self.active.update(enumerate(self.pending, batch["firstIndex"]))
        self.pending = []
        self.save()

    def publish(self, results):
        records, points = [], 0
        for task, args in results:
            row = self.series[task.series]
            record = pool_worker.paired_record(task, row, self.definitions[row["benchmark"]], *args)
            if records and (len(records) >= 64 or points + len(record[1]) > 500):
                transaction(lambda db: pool_db.finish_batch(db, self.key, records))
                records, points = [], 0
            records.append(record)
            points += len(record[1])
        if records:
            transaction(lambda db: pool_db.finish_batch(db, self.key, records))

    def harvest(self, idx, remote, group):
        task_id = remote["id"]
        batch = slaim_upload.identity(group)
        file = self.inbox.file(batch)
        confirmed = []
        charge = remote["state"] == "failed"
        try:
            payload = (json.loads(file.read_bytes()) if file.exists() else
                       self.api.request(f"tasks/{task_id}/files/result.json", retry=False))
            rows = payload["rows"]
            if payload["batch"] != batch or not isinstance(rows, list) or len(rows) > len(group):
                raise ValueError("Invalid batch")
            for task, row in zip(group, rows):
                confirmed.append((task, unpack(row, self.key, task)))
            if not rows:
                raise ValueError("Empty result")
        except URLError as error:
            code = getattr(error, "code", None)
            if code is not None and code < 500 and code not in (404, 429):
                raise
            now = time.monotonic()
            if (remote["state"] != "cancelled" and code != 404
                    and now - self.unavailable.setdefault(idx, now) < 15 * 60):
                return False
            charge = True
            print(f"SLAIM task {task_id} output unavailable", flush=True)
        except (KeyError, ValueError, TypeError, OverflowError, RecursionError):
            charge = True
            print(f"SLAIM task {task_id} invalid output", flush=True)
        self.publish(confirmed)
        tail = group[len(confirmed):]
        if tail:
            # A failed attempt applies only to the first incomplete case.
            # Stop-between-cases and cancellation cost no crash attempt.
            if charge and remote["state"] != "cancelled":
                transaction(lambda db: pool_db.abandon(db, self.key, tail[0]))
                tail = tail[1:]
            if tail:
                self.refund(tail)
        print(f"SLAIM task {task_id}: {len(confirmed)}/{len(group)} validated"
              f" via {'upload' if file.exists() else 'SLAIM'}", flush=True)
        return True

    def forget(self, idx):
        self.inbox.forget(self.active.pop(idx))
        self.unavailable.pop(idx, None)

    def finish_harvests(self, *, wait=False):
        for idx, future in list(self.harvesting.items()):
            if (wait or future.done()) and self.harvesting.pop(idx).result():
                self.forget(idx)

    def collect(self, owned, excluded, mode):
        backlog = ("queued",) if mode == "global" else ("pending", "queued", "lost")
        waiting = 0
        start_failure = None
        before = len(self.active)
        self.finish_harvests()
        indices = {idx: group for idx, group in self.active.items() if idx not in self.harvesting}
        rows = self.api.tasks(self.path, indices) if indices else {}
        for idx, remote in rows.items():
            group, state = self.active[idx], remote["state"]
            queued = state in ("pending", "queued", "lost")
            if queued or state == "running":
                stale = any(t.token not in owned for t in group)
                if stale or (queued and self.series[group[0].series]["sample"] in excluded):
                    remote = self.api.request(f"tasks/{remote['id']}/cancel", {})
                    state = remote["state"]
                if state in ("pending", "queued", "lost", "running"):
                    waiting += state in backlog
                    continue
            if state not in ("succeeded", "failed", "cancelled"):
                raise ValueError("Unknown SLAIM task state")
            if state == "failed" and "exitCode" in remote and remote["exitCode"] is None:
                # A missing upload can never run. Still collect the other
                # results from this poll before stopping and refunding leases.
                start_failure = f"SLAIM task {remote['id']} failed before start: {remote['errorLine']}"
                continue
            if (state == "cancelled" and not remote.get("machine")
                    and not self.inbox.file(slaim_upload.identity(group)).exists()):
                self.refund(group)
                self.forget(idx)
            elif self.executor:
                self.harvesting[idx] = self.executor.submit(self.harvest, idx, remote, group)
            elif self.harvest(idx, remote, group):
                self.forget(idx)
        if start_failure:
            # Normal shutdown cancels queued downloads. Drain them here while
            # the heartbeat still renews leases, then refund unfinished work.
            self.finish_harvests(wait=True)
            raise RuntimeError(start_failure)
        if before != len(self.active):
            self.save()
        return waiting

    def tick(self):
        if not transaction(lambda db: pool_db.pool_revision(db, self.key)):
            print("Calibration pool closed.", flush=True)
            return False
        tokens = [t.token for t in self.leases()]
        check = pool_db.renew_batch if self.restored else pool_db.owned_batch
        owned = transaction(lambda db: check(db, self.key, tokens)) if tokens else set()
        self.restored = False
        if any(t.token not in owned for group in self.pending for t in group):
            # The ambiguous POST may already have started tasks. Cancel its job
            # before releasing any claims, never replay an expired batch.
            raise InterruptedError("Unacknowledged batch lost its lease")
        self.skips = [t for t in self.skips if t.token in owned]
        accepting = True
        job = {}
        if self.path:
            job = self.api.request(self.path)
            if job["cancelled"]:
                return False
            accepting = job["acceptsTasks"]
            if self.pending or self.skips:
                self.submit()
        mode = queue_mode(self.api, job)
        # A paused policy preserves existing queues, even if no nodes are ready.
        free, target, exclude = 0, 0, set()
        if mode != "paused":
            free, exclude = free_slots(self.api.request("machines"), self.args, self.samples)
            if self.samples - exclude:
                # Machine queues can be full of large jobs that do not fit
                # elsewhere. Keep a separate reserve for global placement.
                target = self.args.queue_depth + (free if mode == "legacy" else 0)
        waiting = self.collect(owned, exclude, mode) if self.active else 0
        slots = max(0, target - waiting)
        available = self.args.max_in_flight - len(self.leases())
        count = min(available, slots*self.args.batch_size, 1024)
        if accepting and count > 0 and not self.stop.is_set():
            if not self.path:
                self.path, self.digest = self.api.start(self.key, self.revision, self.args)
                self.inbox.job = self.path
                self.save()

            def pack(tasks):
                idle = max(0, free - waiting)
                spread = idle if len(tasks) < count or count == available else 0
                return slaim_batch.pack(self.args, self.series, tasks, slots, spread=spread)

            claims = pool_db.claim_batch(
                self.key, self.args.timeout_hours*3600, count, lab=True, exclude=exclude,
                retry_limit=180, pack=pack)
            self.pending = [group for group in claims if not group[0].cause]
            self.skips = [group[0] for group in claims if group[0].cause]
            if claims:
                self.save()
                self.submit()
            print(f"{self.key}: {len(self.active)} SLAIM tasks, {len(self.leases())} leases,"
                  f" {sum(map(len, claims))} newly claimed", flush=True)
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
                print(f"Cancelling {self.path}, returning {len(outstanding)} outstanding leases", flush=True)
                self.api.request(self.path + "/cancel", {})
                self.refund(outstanding)
            else:
                self.api.request(self.path + "/close", {})
            for group in [*self.active.values(), *self.pending]:
                self.inbox.forget(group)
            self.journal.unlink(missing_ok=True)

    def run(self, revision):
        with self.inbox.listen():
            self.executor = ThreadPoolExecutor(max_workers=self.args.collectors)
            self.loop(revision)

    def loop(self, revision):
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
            self.executor.shutdown(wait=True, cancel_futures=True)
            self.stop.set()
            self.cleanup()
            thread.join(timeout=2)
        if self.heartbeat_error is not None:
            raise self.heartbeat_error


def main(args):
    import fcntl
    if not workflow.RUN_KEY.fullmatch(args.run_key or ""):
        raise ValueError("Supply a valid --run-key or RUN_KEY")
    local = urlsplit(args.slaim_url).hostname in ("127.0.0.1", "::1", "localhost")
    minimum = 1 if local else 30
    if (min(args.timeout_hours, args.queue_depth, args.max_in_flight, args.cores,
            args.memory_mb, args.disk_mb, args.batch_size, args.batch_seconds,
            args.collectors) <= 0 or not minimum <= args.poll_seconds <= 300
            or not -100 <= args.priority <= 100):
        raise ValueError(f"Require positive limits, poll {minimum}–300 s and priority -100 to 100")
    slaim_artifacts.runtimes(args)
    api = slaim_api.Client(args.slaim_url)
    series = workflow.pool_reference(args.run_key)["series"]
    dispatcher = Dispatcher(args, api, series)
    unknown = dict(args.sample_memory).keys() - dispatcher.samples
    if unknown:
        raise ValueError(f"Unknown sample memory override: {unknown}")
    args.state_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    with dispatcher.journal.with_suffix(".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        # Reject old job formats before contacting the pool or SLAIM.
        resume = dispatcher.journal.exists()
        if resume:
            dispatcher.read_journal()
        # A controller that died before the pool closed must still be able
        # to cancel its stranded job. tick() checks closure before claiming.
        root = slaim_artifacts.checkout(args)
        revision = lab_worker.validate_checkout(args, allow_closed=resume, root=root)
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            signal.signal(sig, lambda *_: dispatcher.stop.set())
        dispatcher.run(revision)
