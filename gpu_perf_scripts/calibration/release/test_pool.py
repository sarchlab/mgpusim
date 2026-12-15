"""Release planner, worker and opt-in transactional queue tests."""
from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from threading import Event
import time
import unittest
from unittest.mock import patch
import uuid

import psycopg

import pool
import pool_db as queue
import pool_plan
import pool_worker
import report_db
import workflow


def example(blocks=1, op="add", sizes=(2, 1), operations=4):
    return dict(benchmark="instruction_cost", kind="micro", sample="instruction_cost",
                axis="iterations", parameters=dict(num_blocks=blocks, instruction=op),
                cases=[dict(x=x, case=x, parameters=dict(ops_per_iter=operations),
                            args=[str(x), str(blocks), op, str(operations)],
                            launches=[["kernel", 1, 1, 1, 1, 1, 1, 100]]) for x in sizes])


class PoolTest(unittest.TestCase):
    def test_baseline(self):
        baseline = workflow.read_reference(workflow.REFERENCES)
        selected = pool_plan.select(baseline, None)
        tasks = list(pool_plan.tasks(selected))
        self.assertEqual(len(tasks), 63777)
        self.assertEqual(len({(r[0], r[2]) for r in tasks}), len(tasks))
        self.assertEqual(sum(r[-1] == 0 for r in tasks), 96)
        self.assertEqual(sum(r[1] == 0 for r in tasks), 13903)
        self.assertEqual(workflow.point_count(selected.values()), 931115)
        last = {}
        for series, _, _, _, _, axes, _ in tasks:
            self.assertGreaterEqual(axes[0], last.get(series, 0))
            last[series] = axes[0]
        split = pool_plan.select(baseline, "parboil_sgemm")
        self.assertEqual(len(split), 1)
        self.assertEqual(len(list(pool_plan.tasks(split))), 22)
        code = pool_plan.select(baseline, "code_fetch_latency")
        families = {r[4] for r in pool_plan.tasks(code)}
        self.assertLess(len(families), len(code))
        stride = pool_plan.select(baseline, "strided_read")
        self.assertEqual(len({r[4] for r in pool_plan.tasks(stride)}), len(stride))

    def test_slots(self):
        self.assertEqual(len(pool.slots(63777, 8, 0)), 40)
        self.assertEqual(pool.slots(2, 8, 7), [1, 2])
        for active, cap, current in [(0, 8, 2), (10, 4, 4), (10, 8, 8)]:
            self.assertEqual(pool.slots(active, cap, current), [])

    def test_full_timeout_discards_prefix_tail_defers(self):
        series = example()
        task = queue.Task(0, 0, 0, None, None, 30000, True)
        with patch("pool_worker.prepare", return_value=("binary", {})), \
                patch("workflow.run_case", return_value={"status": "timeout", "launches": [1]}):
            args = (None, task, series, series["cases"][0], None)
            tail = (None, task._replace(full_budget=False), *args[2:])
            self.assertIsNone(pool_worker.simulate(*tail, time.monotonic()+200))
            result, outcome, _ = pool_worker.simulate(*args, time.monotonic()+21000)
            self.assertEqual(outcome, "timeout")
            self.assertEqual(result["status"], "failed")
            self.assertNotIn("launches", result)
            self.assertIn("timed out", result["reason"])

    def test_slow_preparation_and_extreme_delay(self):
        task = queue.Task(0, 0, 0, None, None, 30000, True)
        series = example()
        args = (None, task, series, series["cases"][0], None, 350*60)
        with patch("pool_worker.prepare", return_value=("binary", {})), \
                patch("workflow.run_case", return_value={"status": "timeout"}) as run, \
                patch("time.monotonic", side_effect=[20*60, 350*60, 349*60]):
            result, outcome, _ = pool_worker.simulate(*args)
            self.assertEqual(outcome, "timeout")
            self.assertEqual(result["status"], "failed")
            self.assertEqual(run.call_args.args[3], 330*60)
            with self.assertRaises(TimeoutError):
                pool_worker.simulate(*args)
            run.assert_called_once()

    def test_lost_lease_interrupts_simulation(self):
        lost = Event()
        lost.set()
        with tempfile.TemporaryDirectory() as root, patch("workflow.COMMON", []):
            with self.assertRaises(InterruptedError):
                workflow.run_case(Path(sys.executable), {"args": ["-c", "import time; time.sleep(10)"]},
                                  Path(root)/"case", 1, lost=lost)

    def test_transaction_retries(self):
        for err in (psycopg.errors.DeadlockDetected, psycopg.errors.SerializationFailure):
            self.assertTrue(report_db.retryable(err()))

    def test_lazy_fixtures(self):
        task = queue.Task(0, 0, 0, None, None, 30000, True)

        def fake(cmd, **kw):
            self.assertNotIn("CALIBRATION_REPORT_DSN", kw["env"])
            if cmd[0] == "go":
                cmd[3].touch()
            else:
                (kw["cwd"]/"env").write_text("FIXTURE=ready\n")

        with tempfile.TemporaryDirectory() as tmp, patch("subprocess.run", side_effect=fake) as run:
            for sample in ["rocblas", "tier4", "aiter_rope", "hipblaslt_gemm",
                           "tinystories_inference", "smollm2_inference"]:
                run.reset_mock()
                for case in [5000001, 5000002]:
                    _, env = pool_worker.prepare(Path(tmp), task, sample, {"case": case},
                                                 time.monotonic()+60)
                    self.assertEqual(env["FIXTURE"], "ready")
                self.assertEqual(run.call_count, 3 if sample.endswith("_inference") else 2)


ADMIN = os.getenv("CALIBRATION_REPORT_TEST_ADMIN_DSN")
INGEST = os.getenv("CALIBRATION_REPORT_TEST_DSN")


@unittest.skipUnless(INGEST and ADMIN, "needs disposable report database with pool.sql")
class QueueTest(unittest.TestCase):
    def setUp(self):
        self.key = f"pool-test-{uuid.uuid4().hex}"
        self.admin = psycopg.connect(ADMIN, autocommit=True)
        self.addCleanup(self.admin.close)
        patcher = patch.dict(os.environ, CALIBRATION_REPORT_DSN=INGEST)
        patcher.start()
        self.addCleanup(patcher.stop)

    def seed(self, *series):
        self.selected = dict(enumerate(series))
        report_db.transaction(lambda db: queue.seed(db, self.key, self.selected, "test", "sha", 4))

    def claim(self, fresh=True):
        return queue.claim(self.key, 21000 if fresh else 1200)

    def finish(self, task, outcome="failed"):
        series = self.selected[task.series]
        case = series["cases"][task.index]
        points = workflow.case_points(series, case, dict(status="failed", reason="test"))
        return report_db.transaction(lambda db: queue.finish(db, self.key, task, points, outcome, 99))

    def test_concurrent_claim_fence_and_replay(self):
        self.seed(*[example(i) for i in range(1, 9)])
        with ThreadPoolExecutor(12) as threads:
            owners = list(filter(None, threads.map(lambda _: self.claim(), range(12))))
        self.assertEqual(len(owners), 8)
        self.assertEqual(len({t.series for t in owners}), 8)
        self.assertTrue(all(t.index == 1 for t in owners))
        self.assertIsNone(self.claim())
        old = owners[0]
        self.assertTrue(report_db.transaction(lambda db: queue.heartbeat(db, self.key, old)))
        self.admin.execute("UPDATE mi300x.task SET lease=now() WHERE token=%s", (old.token,))
        new = self.claim()
        self.assertEqual(new.series, old.series)
        self.assertFalse(self.finish(old))
        self.assertTrue(self.finish(new))
        self.assertTrue(self.finish(new, "timeout"))
        self.assertFalse(report_db.transaction(lambda db: queue.heartbeat(db, self.key, old)))
        successor = self.claim()
        self.assertEqual(successor.position, 1)
        self.assertIsNone(successor.cause)

    def test_tail_and_exhausted(self):
        self.seed(example())
        task = self.claim()
        report_db.transaction(lambda db: queue.defer(db, self.key, task))
        self.assertIsNone(self.claim(False))
        for i in range(queue.MAX_ATTEMPTS):
            self.assertEqual(self.claim().index, 1)
            report_db.transaction(lambda db: queue.summary(db, self.key))
        self.assertIsNone(self.claim())
        counts, active = report_db.transaction(lambda db: queue.summary(db, self.key, True))
        self.assertEqual(counts, {"exhausted": 1, "queued": 1, "state": "failed"})
        self.assertEqual(active, 0)

    def test_timeout_dominance_and_incomparable(self):
        self.seed(example(2), example(4), example(1), example(4, "other"),
                  example(4, operations=2), example(2, operations=8))
        task = self.claim()
        self.assertEqual(task.series, 0)
        self.finish(task, "timeout")
        pruned = self.admin.execute("""
            SELECT series,position FROM mi300x.task
            WHERE run_key=%s AND cause IS NOT NULL ORDER BY 1,2
        """, (self.key,)).fetchall()
        self.assertEqual(pruned, [(0, 1), (1, 0), (1, 1), (5, 0), (5, 1)])

    def test_upload_rollback_and_report(self):
        self.seed(example())
        self.seed(example())
        task = self.claim()
        with self.assertRaises(psycopg.Error):
            report_db.transaction(lambda db: queue.finish(db, self.key, task, [{}], "timeout", 1))
        self.assertIsNone(self.claim())
        self.finish(task, "timeout")
        skipped = self.claim()
        self.assertIn("series 0", skipped.cause)
        definition = workflow.benchmark_definitions(self.selected.values())["instruction_cost"]
        with tempfile.TemporaryDirectory() as root:
            self.assertTrue(pool_worker.process(self.key, skipped, self.selected[0],
                                                definition, Path(root), time.monotonic()+600))
        counts, active = report_db.transaction(lambda db: queue.summary(db, self.key, True))
        self.assertEqual(counts, {"timeout": 1, "skipped": 1, "state": "completed"})
        self.assertEqual(active, 0)
        rows = self.admin.execute("""
            SELECT state,symbol FROM cr.observations o JOIN cr.benchmarks b ON b.id=o.benchmark_id
            WHERE b.run_id=(SELECT id FROM cr.runs WHERE key=%s) AND state IS NOT NULL
            ORDER BY state
        """, (self.key,)).fetchall()
        self.assertEqual(rows, [("failed", None), ("unsupported", "↷")])

    def test_history_then_oldest_and_global_deadline(self):
        self.seed(example(1), example(2), example(3))
        self.assertEqual(self.claim().series, 0)
        self.admin.execute("""
            UPDATE mi300x.task SET estimate=CASE WHEN series=2 THEN 10 ELSE NULL END
            WHERE run_key=%s
        """, (self.key,))
        self.assertEqual(self.claim().series, 2)
        self.assertEqual(queue.claim(self.key, 21000, oldest=True).series, 1)
        self.admin.execute("UPDATE mi300x.pool SET deadline=now() WHERE run_key=%s", (self.key,))
        counts, active = report_db.transaction(lambda db: queue.summary(db, self.key))
        self.assertEqual(active, 0)
        self.assertEqual(counts, {"queued": 6})
        self.assertIsNone(self.claim())

    def test_numerical_failure_does_not_prune(self):
        self.seed(example())
        task = self.claim()
        self.finish(task, "verification_failed")
        self.assertIsNone(self.claim().cause)

    def test_live_claim_is_never_pruned(self):
        self.seed(example(1), example(2))
        first = self.claim()
        running = self.claim()
        self.finish(first, "timeout")
        self.assertTrue(self.finish(running))
        self.assertIsNotNone(self.claim().cause)

    def test_worker_uploads_all_launches_and_records_history(self):
        series = example(sizes=(1,))
        series["cases"][0]["launches"] *= 2
        self.seed(series)
        launches = [["kernel", 1, 1, 1, 1, 1, 1, 88]] * 2
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, RUNNER_TEMP=tmp), \
                patch("workflow.read_reference", return_value={"series": [series]}), \
                patch("pool_worker.prepare", return_value=("binary", {})), \
                patch("workflow.run_case", return_value=dict(status="complete", launches=launches)) as run:
            pool_worker.worker(self.key, time.time(), 1)
            run.assert_called_once()
        counts, active = report_db.transaction(lambda db: queue.summary(db, self.key, True))
        self.assertEqual(counts, {"complete": 1, "state": "completed"})
        self.assertEqual(active, 0)
        self.assertEqual(self.admin.execute("""
            SELECT count(*) FROM cr.observations o JOIN cr.benchmarks b ON b.id=o.benchmark_id
            WHERE b.run_id=(SELECT id FROM cr.runs WHERE key=%s) AND o.value=88
        """, (self.key,)).fetchone()[0], 2)
        self.key += "-next"
        self.seed(series)
        estimate, = self.admin.execute(
            "SELECT estimate FROM mi300x.task WHERE run_key=%s", (self.key,)).fetchone()
        self.assertLess(estimate, 900)


    def test_global_tail_and_setup_faults_do_not_prune(self):
        self.seed(example())
        self.admin.execute("UPDATE mi300x.pool SET deadline=now()+interval '2 hours' WHERE run_key=%s",
                           (self.key,))
        task = self.claim()
        self.assertFalse(task.full_budget)
        report_db.transaction(lambda db: queue.defer(db, self.key, task))
        self.assertIsNone(self.claim())
        self.admin.execute("UPDATE mi300x.pool SET deadline=now()+interval '7 hours' WHERE run_key=%s",
                           (self.key,))
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, RUNNER_TEMP=tmp), \
                patch("workflow.read_reference", return_value={"series": [self.selected[0]]}), \
                patch("pool_worker.prepare", side_effect=subprocess.TimeoutExpired("build", 900)), \
                patch("workflow.run_case") as run:
            for _ in range(queue.MAX_ATTEMPTS):
                pool_worker.worker(self.key, time.time(), 1)
                counts, _ = report_db.transaction(lambda db: queue.summary(db, self.key))
            run.assert_not_called()
        self.assertEqual(counts, {"queued": 1, "exhausted": 1})
