"""Offline SLAIM protocol checks and disposable-Postgres dispatcher tests."""
from argparse import ArgumentParser
import hashlib
from http.client import IncompleteRead
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
from unittest.mock import patch
from urllib.error import HTTPError, URLError
import uuid

import psycopg

import lab_worker
import pool_db
import report_db
import slaim_api
import slaim_task
import slaim_worker as feeder
from test_pool import ADMIN, INGEST, example


def options(*extra):
    parser = ArgumentParser()
    lab_worker.arguments(parser)
    feeder.arguments(parser)
    return parser.parse_args(["--run-key", "mgpusim-mi300x-" + uuid.uuid4().hex, *extra])


def machine(**changes):
    return dict({"status": "ready", "os": "linux", "draining": False, "labels": ["mgpusim"],
                 "capacity": {"cores": 8, "memoryMb": 16384}, "freeDiskMb": 10000,
                 "usedCores": 2, "scheduledMemoryMb": 4096}, **changes)


class ProtocolTest(unittest.TestCase):
    def test_capacity(self):
        args = options("--queue-depth", "2", "--sample-memory", "big=20000")
        samples = {"big", "small"}
        for unavailable in [[], [machine(status="error")], [machine(draining=True)],
                            [machine(labels=[])], [machine(freeDiskMb=10)]]:
            self.assertEqual(feeder.capacity(unavailable, args, samples), (0, samples))
        self.assertEqual(feeder.capacity([machine()], args, samples), (5, {"big"}))
        self.assertEqual(feeder.capacity([machine(usedCores=8)], args, samples), (2, {"big"}))

    def test_remote_never_receives_private_credentials_or_reference(self):
        args = options("--sample-memory", "instruction_cost=8192")
        task = pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)
        series = dict(example(), device="mi355x")
        with patch.dict(os.environ, SLAIM_TOKEN="personal-secret", CALIBRATION_REPORT_DSN="private-dsn"):
            spec = feeder.task_spec(args, "abc", series, task)
        for secret in ("personal-secret", "private-dsn", "launches", str(task.token)):
            self.assertNotIn(secret, json.dumps(spec))
        self.assertEqual(json.loads(spec["env"]["MGPUSIM_CASE"])["device"], "mi355x")
        self.assertEqual(spec["resources"]["memoryMb"], 8192)
        subprocess.run(["sh", "-n"], input=spec["command"], text=True, check=True)

    def test_remote_command_packages_one_case_and_keeps_only_the_result(self):
        # Exercise the same shell, preparation and SQLite reader as a real node.
        # Replace only the expensive go build with a stub sample executable.
        args = options()
        task = pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            taskdir = home/"task"
            taskdir.mkdir()
            archive = home/"source.tar.gz"
            with tarfile.open(archive, "w:gz") as bundle:
                for script in Path(__file__).parent.glob("*.py"):
                    bundle.add(script, "gpu_perf_scripts/calibration/release/" + script.name)
            digest = hashlib.sha256(archive.read_bytes()).hexdigest()
            spec = feeder.task_spec(args, digest, dict(example(), device="mi355x"), task)
            (home/"curl").write_text("""#!/bin/sh
set -eu
case "$*" in *job-only*) exit 1;; esac
test "$6" = -H && test "$7" = @- || exit 1
read -r header
test "$header" = "Authorization: Bearer job-only"
cp "$HOME/source.tar.gz" "$9"
""")
            (home/"go").write_text("""#!/bin/sh
set -eu
test -z "${SLAIM_JOB_TOKEN:-}"
test -z "${CALIBRATION_REPORT_DSN:-}"
cat > "$3" <<'PROGRAM'
#!/usr/bin/env python3
import sys, sqlite3
assert sys.argv[1:3] == ['-arch=cdna4','-gpu=mi355x']
with sqlite3.connect('timing.sqlite3') as db:
    db.execute('CREATE TABLE mgpusim_kernel_dispatches (Location, Kernel, GridX, GridY, GridZ, GroupX, GroupY, GroupZ, StartPS, EndPS, TaskID)')
    db.execute("INSERT INTO mgpusim_kernel_dispatches VALUES (0,'kernel',1,1,1,1,1,1,0,123000,1)")
PROGRAM
chmod +x "$3"
""")
            for name in ("go", "curl"):
                (home/name).chmod(0o700)
            env = dict(spec["env"], HOME=tmp, PATH=f"{tmp}:{Path(sys.executable).parent}:{os.environ['PATH']}",
                       SLAIM_JOB_TOKEN="job-only", SLAIM_JOB_ID="1", SLAIM_URL="https://head.test")
            subprocess.run(["sh", "-c", spec["command"]], env=env, cwd=taskdir, check=True)
            self.assertEqual([p.name for p in taskdir.iterdir()], ["result.json"])
            data = json.loads((taskdir/"result.json").read_text())
            result, state, _ = feeder.unpack(data, args.run_key, task)
            self.assertEqual(state, "complete")
            self.assertEqual(result["launches"][0][-1], 123)

    def test_timeout_and_identity(self):
        task = pool_db.Task(1, 0, 2, uuid.uuid4(), None, 86400, True)
        payload = dict(run="run", series=1, index=2, seconds=86400,
                       result={"status": "timeout", "launches": ["partial"]})
        result, outcome, _ = feeder.unpack(payload, "run", task)
        self.assertEqual((result["status"], outcome), ("failed", "timeout"))
        self.assertNotIn("launches", result)
        for bad in [dict(run="other"), dict(index=1), dict(seconds=15), dict(seconds=float("nan"))]:
            with self.assertRaises(ValueError):
                feeder.unpack(dict(payload, **bad), "run", task)

    def test_malformed_result_is_not_a_simulation_outcome(self):
        task = pool_db.Task(1, 0, 2, uuid.uuid4(), None, 86400, True)
        for result in [dict(status="failed"), dict(status="complete"),
                       dict(status="complete", launches=[[]]),
                       dict(status="complete", launches=[["kernel", 1, 1, 1, 1, 1, 1, "bad"]])]:
            with self.subTest(result=result), self.assertRaises(ValueError):
                feeder.unpack(dict(run="run", series=1, index=2, seconds=10, result=result),
                              "run", task)

    def test_interrupted_simulator_fails_the_remote_task(self):
        case = dict(sample="test", args=["-c", "import os; os.kill(os.getpid(), 9)"], device="mi300x")
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, MGPUSIM_CASE=json.dumps(case)), \
                patch("pool_worker.prepare", return_value=(Path(sys.executable), {})), \
                patch("workflow.COMMON", []), self.assertRaises(subprocess.CalledProcessError) as error:
            slaim_task.run(Path(tmp), "run", 1, 0, 30)
        self.assertEqual(error.exception.returncode, -9)

    def test_transport_errors_can_be_retried_by_the_controller(self):
        with patch.dict(os.environ, SLAIM_TOKEN="local"):
            api = slaim_api.Client("https://head.test")
        for error in [TimeoutError(), IncompleteRead(b"")]:
            with patch.object(api.http, "open", side_effect=error), self.assertRaises(URLError):
                api.request("machines", retry=False)

    def test_temporary_heartbeat_failure_keeps_renewing(self):
        args = options()
        d = feeder.Dispatcher(args, FakeAPI(args.run_key), [example()])
        d.active[0] = pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)
        failures = [psycopg.OperationalError(), TimeoutError(), {d.active[0].token}]
        with patch.object(d.stop, "wait", side_effect=[False, False, False, True]), \
                patch("slaim_worker.transaction", side_effect=failures) as renew:
            d.heartbeat()
        self.assertEqual(renew.call_count, 3)
        self.assertFalse(d.stop.is_set())

    def test_fatal_heartbeat_and_tick_errors_propagate(self):
        args = options()
        d = feeder.Dispatcher(args, FakeAPI(args.run_key), [example()])
        d.active[0] = pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)
        with patch("slaim_worker.Thread") as thread, patch.object(d.stop, "wait", return_value=False), \
                patch("slaim_worker.transaction", side_effect=psycopg.ProgrammingError()):
            thread.return_value.start.side_effect = d.heartbeat
            with self.assertRaises(psycopg.ProgrammingError):
                d.run("sha")
        for error in (InterruptedError(), psycopg.ProgrammingError()):
            d = feeder.Dispatcher(args, FakeAPI(args.run_key), [example()])
            with patch.object(d, "tick", side_effect=error), self.assertRaises(type(error)):
                d.run("sha")

    def test_sparse_poll_and_insecure_url(self):
        with self.assertRaises(ValueError):
            slaim_api.Client("http://remote.test")
        with patch.dict(os.environ, SLAIM_TOKEN="local"):
            api = slaim_api.Client("https://head.test")
        with patch.object(api, "request", side_effect=[[{"idx": 4}], [{"idx": 10500}]]) as req:
            self.assertEqual(set(api.tasks("jobs/1", {4: 1, 10500: 2})), {4, 10500})
        self.assertEqual([call.args[0] for call in req.call_args_list],
                         ["jobs/1/tasks?offset=4&limit=1", "jobs/1/tasks?offset=10500&limit=1"])


class FakeAPI:
    base = "https://head.test/api/"

    def __init__(self, key):
        self.key = key
        self.batches = {}
        self.rows = []
        self.ready = [machine()]
        self.end = None
        self.accepting = True

    def start(self, *args):
        return "jobs/1", "digest"

    def request(self, path, data=None, *, retry=True):
        if path == "machines":
            return self.ready
        if path == "jobs/1":
            return dict(acceptsTasks=self.accepting, cancelled=False, name=self.key)
        if path == "jobs/1/tasks":
            if data["batchId"] not in self.batches:
                if not self.accepting:
                    with HTTPError(path, 409, "closed", {}, None) as error:
                        raise error
                self.batches[data["batchId"]] = dict(firstIndex=len(self.rows), count=len(data["tasks"]))
                for _ in data["tasks"]:
                    self.rows.append(dict(state="pending", id=len(self.rows)+1))
            return {"batch": self.batches[data["batchId"]]}
        if path in ("jobs/1/cancel", "jobs/1/close"):
            self.end = path
            return {}
        if path.startswith("tasks/"):
            row = self.rows[int(path.split("/")[1])-1]
            if path.endswith("/cancel"):
                row["state"] = "cancelled"
                return row
            if isinstance(row["output"], Exception):
                raise row["output"]
            return row["output"]
        raise AssertionError(path)

    def tasks(self, path, active):
        return {i: self.rows[i] for i in active}


@unittest.skipUnless(INGEST and ADMIN, "needs disposable report database with pool.sql")
class DispatcherTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.args = options("--max-in-flight", "2", "--state-dir", tmp.name)
        self.key = self.args.run_key
        self.api = FakeAPI(self.key)
        self.series = [example(i) for i in range(1, 4)]
        self.db = psycopg.connect(ADMIN, autocommit=True)
        self.addCleanup(self.db.close)
        patcher = patch.dict(os.environ, CALIBRATION_REPORT_DSN=INGEST)
        patcher.start()
        self.addCleanup(patcher.stop)
        report_db.transaction(lambda db: pool_db.seed(
            db, self.key, dict(enumerate(self.series)), "test", "sha", 1))
        self.d = self.dispatcher()

    def dispatcher(self):
        d = feeder.Dispatcher(self.args, self.api, self.series)
        d.revision = "sha"
        return d

    def leases(self):
        return self.db.execute("SELECT count(lease) FROM mi300x.task WHERE run_key=%s",
                               (self.key,)).fetchone()[0]

    def succeed(self, idx):
        t = self.d.active[idx]
        self.api.rows[idx].update(state="succeeded", output=dict(
            run=self.key, series=t.series, index=t.index, seconds=20,
            result=dict(status="complete", launches=[["kernel", 1, 1, 1, 1, 1, 1, 123]])))

    def test_refill_drain_and_resume(self):
        self.api.ready = []
        self.assertTrue(self.d.tick())
        self.assertEqual(self.leases(), 0)
        self.api.ready = [machine()]
        self.assertTrue(self.d.tick())
        self.assertEqual(self.leases(), 2)
        self.d = self.dispatcher()
        self.d.restore()
        self.assertEqual(self.d.journal.stat().st_mode & 0o777, 0o600)
        self.assertTrue(self.d.tick())
        self.assertEqual(len(self.api.rows), 2)
        for _ in range(6):
            self.assertLessEqual(self.leases(), 2)
            self.succeed(min(self.d.active))
            active = self.d.tick()
        self.assertFalse(active)
        self.d.cleanup()
        self.assertEqual(self.leases(), 0)
        self.assertEqual(self.api.end, "jobs/1/close")
        self.assertEqual(self.db.execute("SELECT count(*) FROM mi300x.task WHERE run_key=%s "
                                         "AND outcome='complete'", (self.key,)).fetchone()[0], 6)

    def test_ambiguous_post_replays_same_batch(self):
        with patch.object(self.d, "save") as save:
            original = feeder.Dispatcher.save
            def crash_after_post():
                if self.api.rows:
                    raise OSError("crash")
                original(self.d)
            save.side_effect = crash_after_post
            with self.assertRaises(OSError):
                self.d.tick()
        self.d = self.dispatcher()
        self.d.restore()
        self.assertEqual(len(self.d.pending), 2)
        self.d.tick()
        self.assertEqual(len(self.api.rows), 2)
        self.d.cleanup()
        self.assertEqual(self.api.end, "jobs/1/cancel")
        self.assertEqual(self.leases(), 0)
        self.assertEqual(self.db.execute("SELECT sum(attempts) FROM mi300x.task WHERE run_key=%s",
                                         (self.key,)).fetchone()[0], 0)

    def test_lost_lease_cannot_consume_other_workers_result(self):
        self.d.tick()
        old = self.d.active[0]
        self.db.execute("UPDATE mi300x.task SET lease=now() WHERE run_key=%s AND token=%s",
                        (self.key, old.token))
        other = pool_db.claim_batch(self.key, 86400, 5, lab=True)
        self.assertIn(old.series, {t.series for t in other})
        self.d.tick()
        self.assertEqual(self.api.rows[0]["state"], "cancelled")
        self.assertIn(1, self.d.active)
        self.d.cleanup()
        self.assertEqual(self.leases(), len(other))

    def test_capacity_loss_refunds_waiting_but_preserves_running(self):
        self.d.tick()
        self.api.rows[0]["state"] = "running"
        self.api.ready = []
        self.d.tick()
        self.assertEqual(self.leases(), 1)
        self.assertEqual(list(self.d.active), [0])
        self.assertEqual(self.api.rows[1]["state"], "cancelled")
        self.api.ready = [machine()]
        self.d.tick()
        self.assertEqual(self.leases(), 2)
        self.d.cleanup()

    def test_stale_result_does_not_advance_series(self):
        self.d.tick()
        task = self.d.active[0]
        self.succeed(0)
        self.api.rows[0]["output"]["run"] = "other"
        self.api.ready = []
        self.d.tick()
        self.assertEqual(self.db.execute(
            "SELECT outcome,lease,attempts FROM mi300x.task WHERE run_key=%s AND series=%s "
            "AND position=0", (self.key, task.series)).fetchone(), (None, None, 1))
        self.d.cleanup()

    def test_closed_pool_and_lab_only(self):
        task = pool_db.claim(self.key, 86400)
        report_db.transaction(lambda db: pool_db.defer(db, self.key, task, lab_only=True))
        self.d.tick()
        self.assertIn(task.series, [t.series for t in self.d.active.values()])
        self.db.execute("UPDATE mi300x.pool SET closed=true WHERE run_key=%s", (self.key,))
        self.assertFalse(self.d.tick())
        self.d.cleanup()
        self.assertEqual(self.api.end, "jobs/1/cancel")
        self.assertEqual(self.leases(), 0)
        self.assertFalse(pool_db.claim_batch(self.key, 86400, 2, lab=True))

    def test_recover_closed_pool_only_with_journal_and_same_revision(self):
        self.d.tick()
        self.db.execute("UPDATE mi300x.pool SET closed=true WHERE run_key=%s", (self.key,))
        self.args.poll_seconds = 30
        with patch("pathlib.Path.cwd", return_value=Path(__file__).resolve().parents[3]), \
                patch("subprocess.check_output", side_effect=["sha", b"", "other", b"", "sha", b""]), \
                patch("workflow.pool_reference", return_value=dict(series=self.series)), \
                patch("slaim_api.Client", return_value=self.api), patch("signal.signal") as install:
            with self.assertRaises(ValueError):
                lab_worker.validate_checkout(self.args)
            with self.assertRaises(ValueError):
                feeder.main(self.args)
            self.assertEqual(self.leases(), 2)
            feeder.main(self.args)
            self.assertIn(signal.SIGHUP, [call.args[0] for call in install.call_args_list])
        self.assertEqual(self.api.end, "jobs/1/cancel")
        self.assertEqual(self.leases(), 0)

    def test_temporary_database_outage_keeps_remote_results(self):
        self.d.tick()
        self.api.accepting = False
        self.succeed(0)
        self.succeed(1)
        self.args.poll_seconds = 0
        transaction = feeder.transaction
        errors = [psycopg.OperationalError(), TimeoutError()]

        def intermittent(operation):
            if errors:
                self.assertEqual(self.leases(), 2)
                self.assertIsNone(self.api.end)
                raise errors.pop()
            return transaction(operation)

        with patch("slaim_worker.transaction", side_effect=intermittent):
            self.d.run("sha")
        self.assertEqual(self.api.end, "jobs/1/close")
        self.assertEqual(self.db.execute(
            "SELECT count(*), sum(attempts) FROM mi300x.task WHERE run_key=%s "
            "AND outcome='complete'", (self.key,)).fetchone(), (2, 2))

    def test_close_drains_and_collects_other_results_while_worker_unreachable(self):
        self.d.tick()
        self.api.accepting = False
        self.succeed(0)
        self.succeed(1)
        output = self.api.rows[0]["output"]
        self.api.rows[0]["output"] = HTTPError("node", 502, "offline", {}, None)
        self.addCleanup(self.api.rows[0]["output"].close)
        self.assertTrue(self.d.tick())
        self.assertEqual(list(self.d.active), [0])
        self.assertEqual(self.leases(), 1)
        self.api.rows[0]["output"] = output
        self.assertFalse(self.d.tick())
        self.d.cleanup()
        self.assertEqual(self.api.end, "jobs/1/close")
        self.assertEqual(len(self.api.rows), 2)
        self.assertEqual(self.leases(), 0)
        self.assertEqual(self.db.execute("SELECT count(*) FROM mi300x.task WHERE run_key=%s "
                                         "AND outcome='complete'", (self.key,)).fetchone()[0], 2)

    def test_unreachable_output_has_a_deadline(self):
        self.d.tick()
        self.api.accepting = False
        self.succeed(0)
        self.api.rows[0]["output"] = URLError("offline")
        self.d.unavailable[0] = time.monotonic() - 901
        self.d.tick()
        self.assertEqual(list(self.d.active), [1])
        self.assertEqual(self.leases(), 1)
        self.d.cleanup()

    def test_close_before_append_refunds_only_refused_batch(self):
        self.d.tick()
        self.api.rows[0]["state"] = "running"
        self.succeed(1)
        original = self.d.submit
        def close_then_submit():
            self.api.accepting = False
            original()
        with patch.object(self.d, "submit", side_effect=close_then_submit):
            self.assertTrue(self.d.tick())
        self.assertEqual(list(self.d.active), [0])
        self.assertEqual(self.leases(), 1)
        self.assertEqual(self.db.execute("SELECT sum(attempts) FROM mi300x.task WHERE run_key=%s",
                                         (self.key,)).fetchone()[0], 2)
        self.d.cleanup()
