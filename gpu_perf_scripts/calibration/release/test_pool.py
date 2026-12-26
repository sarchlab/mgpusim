"""Release planner, worker and opt-in transactional queue tests."""
from concurrent.futures import ThreadPoolExecutor
import os
import signal
from pathlib import Path
import subprocess
import sys
import tempfile
from threading import Event
import time
import unittest
from unittest.mock import Mock, patch
import uuid

import psycopg

import lab_worker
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
        baseline = workflow.pool_reference("mgpusim-mi300x-preview-1")
        selected = pool_plan.select(baseline, None)
        tasks = list(pool_plan.tasks(selected))
        self.assertEqual(len(tasks), 46984)
        self.assertEqual(len({r[3] for r in tasks}), len(tasks))
        self.assertEqual(len({(r[0], r[2]) for r in tasks}), len(tasks))
        self.assertEqual(sum(r[-1] == 0 for r in tasks), 102)
        self.assertEqual(sum(r[1] == 0 for r in tasks), 10306)
        self.assertEqual(workflow.point_count(selected.values()), 944692)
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
        self.assertEqual(len(pool.slots(46984, 8, 0)), 40)
        self.assertEqual(pool.slots(2, 8, 7), [1, 2])
        for active, cap, current in [(0, 8, 2), (10, 4, 4), (10, 8, 8)]:
            self.assertEqual(pool.slots(active, cap, current), [])

    def test_hosted_draw_uses_current_remaining_counts_and_falls_back(self):
        task = queue.Task(0, 0, 0, None, None, 600, False)
        rng = Mock()
        rng.choices.side_effect = [["a"], ["b"], ["b"]]
        counts = [{"a": 46984, "b": 3056}, {"a": 2, "b": 3}, {"a": 1, "b": 2}]
        with patch.object(report_db, "transaction", side_effect=counts), \
                patch.object(queue, "claim", side_effect=[task, None, task, psycopg.DataError(), task]) as claim:
            for _ in counts:
                self.assertEqual(queue.claim_hosted(["a", "b"], 21000, rng=rng), ("a", task))
            self.assertEqual([c.kwargs["weights"] for c in rng.choices.call_args_list],
                             [[46984, 3056], [2, 3], [1, 2]])
            self.assertEqual([c.args[0] for c in claim.call_args_list], ["a", "b", "a", "b", "a"])

    def test_unknown_hosted_commit_does_not_claim_another_configuration(self):
        with patch.object(report_db, "transaction", return_value={"a": 1, "b": 1}), \
                patch.object(queue, "claim", side_effect=psycopg.OperationalError()) as claim:
            with self.assertRaises(psycopg.OperationalError):
                queue.claim_hosted(["a", "b"], 21000)
            claim.assert_called_once()

    def test_hosted_worker_isolates_deadlines_fixtures_and_deferral(self):
        def reference(key):
            return {"series": [dict(example(), device=key)]}

        task = queue.Task(0, 0, 0, None, None, 600, False)
        other = task._replace(seconds_left=20000)
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, RUNNER_TEMP=tmp), \
                patch.object(workflow, "pool_reference", side_effect=reference), \
                patch.object(queue, "claim_hosted", side_effect=[("mi300x", task), ("mi355x", other),
                                                                 ("mi355x", other), None]) as claim, \
                patch.object(pool_worker, "process", side_effect=[False, True, True]) as process:
            pool_worker.worker(["mi300x", "mi355x"], time.time(), 7)
        calls = [call.args for call in process.call_args_list]
        self.assertEqual([args[2]["device"] for args in calls], ["mi300x", "mi355x", "mi355x"])
        self.assertNotEqual(calls[0][4], calls[1][4])
        self.assertGreater(calls[1][5] - calls[0][5], 19000)
        self.assertEqual([c.kwargs["oldest"] for c in claim.call_args_list], [False, True, False, False])

    def test_hosted_failure_keeps_serving_peer_before_exit(self):
        def acquire(keys, *args, **kwargs):
            attempts.append(list(keys))
            return (next(iter(keys)), task) if len(attempts) < 3 else None

        task = queue.Task(0, 0, 0, None, None, 20000, False)
        for error in (ValueError("pairing"), psycopg.OperationalError("publish"), OSError("build")):
            attempts = []
            with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, RUNNER_TEMP=tmp), \
                    patch.object(workflow, "pool_reference", return_value={"series": [example()]}), \
                    patch.object(queue, "claim_hosted", side_effect=acquire), \
                    patch.object(pool_worker, "process", side_effect=[error, True]) as process, \
                    patch.object(report_db, "transaction", side_effect=TimeoutError("abandon")):
                with self.assertRaises(ExceptionGroup):
                    pool_worker.worker(["a", "b"], time.time(), 1)
                self.assertEqual(attempts, [["a", "b"], ["b"], ["b"]])
                self.assertEqual([c.args[0] for c in process.call_args_list], ["a", "b"])

    def test_timeout_discards_prefix_even_on_a_short_tail(self):
        series = example()
        task = queue.Task(0, 0, 0, None, None, 30000, True)
        with patch("pool_worker.prepare", return_value=("binary", {})), \
                patch("workflow.run_case", return_value={"status": "timeout", "launches": [1]}):
            args = (None, task, series, series["cases"][0], None)
            tail = (None, task._replace(full_budget=False), *args[2:])
            self.assertEqual(pool_worker.simulate(*tail, time.monotonic()+200)[1], "timeout")
            result, outcome, _ = pool_worker.simulate(*args, time.monotonic()+21000)
            self.assertEqual(outcome, "timeout")
            self.assertEqual(result["status"], "failed")
            self.assertNotIn("launches", result)
            self.assertIn("timed out", result["reason"])

    def test_lab_memory_and_capacity(self):
        import lab_memory
        with self.assertRaises(ValueError):
            lab_memory.configure(21, 20, 2)
        with patch("pathlib.Path.read_text", return_value="0::/wrong.scope"):
            with self.assertRaises(RuntimeError):
                lab_memory.configure(18, 20, 2)
        with tempfile.TemporaryDirectory() as tmp, patch("os.getloadavg", return_value=(1, 1, 1)), \
                patch("os.sched_getaffinity", create=True, return_value={0, 1}):
            slot = Path(tmp)
            (slot/"memory.events").write_text("oom 2\noom_kill 1\n")
            self.assertEqual(lab_memory.oom_count(slot), 1)
            task = queue.Task(0, 0, 0, None, None, 86400, True)
            with patch("pool_worker.prepare", return_value=("binary", {})), \
                    patch("workflow.run_case", return_value={"status": "failed"}), \
                    patch("lab_memory.oom_count", side_effect=[0, 1]):
                result, outcome, _ = pool_worker.simulate(
                    slot, task, example(), example()["cases"][0], slot, time.monotonic()+120,
                    lab=True, slot=slot)
                self.assertEqual(outcome, "failed")
                self.assertIn("OOM", result["reason"])
            args = unittest.mock.Mock(memory_reserve_gib=3, memory_high_gib=18)
            with patch("pathlib.Path.read_text", return_value="MemAvailable: 100 kB"):
                self.assertFalse(lab_worker.capacity(args, slot))
            with patch("pathlib.Path.read_text", side_effect=[
                    "MemAvailable: 5000000 kB", str(19 * lab_memory.GIB), "inactive_file 0"]):
                self.assertFalse(lab_worker.capacity(args, slot))
            with patch("pathlib.Path.read_text", return_value="MemAvailable: 5000000 kB"):
                self.assertTrue(lab_worker.capacity(args, None))

    def test_setup_signal_and_fault(self):
        for sig, refund in [(signal.SIGTERM, True), (signal.SIGKILL, True),
                            (signal.SIGABRT, False), (signal.SIGSEGV, False)]:
            stop = Event()
            with self.subTest(sig=sig), \
                    patch("pool_worker.process", side_effect=subprocess.CalledProcessError(-sig, "setup")), \
                    patch("report_db.transaction", side_effect=lambda f: f(None)), \
                    patch("pool_db.abandon") as abandon:
                args = ("key", "token", example(), {}, None, 0, None, stop)
                if refund:
                    lab_worker.execute(*args)
                    abandon.assert_called_once_with(None, "key", "token", refund=True)
                else:
                    with self.assertRaises(subprocess.CalledProcessError):
                        lab_worker.execute(*args)
                    abandon.assert_called_once_with(None, "key", "token")
                self.assertTrue(stop.is_set())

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
            pool_worker.prepare(Path(tmp), task, "aiter_rope", {"case": 5000001},
                                time.monotonic()+60, lab=True)
            self.assertEqual([call.kwargs["start_new_session"] for call in run.call_args_list],
                             [True, True])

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

    def test_hosted_weights_and_blocked_series_fallback(self):
        self.seed(example(sizes=(1, 2, 3, 4, 5, 6)))
        peer = self.key + "-peer"
        report_db.transaction(lambda db: queue.seed(db, peer, {0: example()}, "test", "sha", 4))
        keys = [self.key, peer]

        def counts(exclude=None):
            return report_db.transaction(lambda db: queue.hosted_weights(db, keys, 21000, exclude or {}))

        self.assertEqual(counts(), {self.key: 6, peer: 2})
        self.assertEqual(counts({self.key: {"instruction_cost"}}), {peer: 2})
        rng = Mock()
        rng.choices.return_value = [self.key]
        first, held = queue.claim_hosted(keys, 21000, rng=rng)
        self.assertEqual(first, self.key)
        # The other five configurations carry weight but await the leased head.
        second, other = queue.claim_hosted(keys, 21000, rng=rng)
        self.assertEqual(second, peer)
        self.assertNotEqual(held.token, other.token)
        rng.choices.assert_called_with(keys, weights=[5, 2])
        self.assertTrue(self.finish(held))
        self.admin.execute("UPDATE mi300x.task SET attempts=3 WHERE run_key=%s AND position=4", (first,))
        self.admin.execute("UPDATE mi300x.task SET lab_only=true WHERE run_key=%s AND position=5", (first,))
        self.assertEqual(counts(), {first: 3, peer: 1})
        self.admin.execute("UPDATE mi300x.task SET lease=now() WHERE token=%s", (other.token,))
        self.assertEqual(counts(), {first: 3, peer: 2})
        self.admin.execute("UPDATE mi300x.pool SET deadline=now() WHERE run_key=%s", (first,))
        self.assertEqual(counts(), {peer: 2})
        self.admin.execute("UPDATE mi300x.pool SET closed=true WHERE run_key=%s", (peer,))
        self.assertEqual(counts(), {})
        self.assertIsNone(queue.claim_hosted(keys, 21000))

    def test_hosted_claim_replays_lost_commit_without_a_second_draw(self):
        self.seed(example())
        peer = self.key + "-peer"
        report_db.transaction(lambda db: queue.seed(db, peer, {0: example()}, "test", "sha", 4))
        transaction = report_db.transaction

        def replay(operation, **options):
            result = transaction(operation, **options)
            if isinstance(result, list):
                again = transaction(operation, **options)
                self.assertEqual([task.token for task in result], [task.token for task in again])
                return again
            return result

        rng = Mock()
        rng.choices.return_value = [peer]
        with patch.object(report_db, "transaction", side_effect=replay):
            key, _ = queue.claim_hosted([self.key, peer], 21000, rng=rng)
        self.assertEqual(key, peer)
        rng.choices.assert_called_once()
        self.assertEqual(self.admin.execute(
            "SELECT sum(attempts) FROM mi300x.task WHERE run_key IN (%s,%s)", (self.key, peer)).fetchone()[0], 1)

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

    def test_batches_and_hosted_claims_do_not_overlap(self):
        self.seed(*(example(i) for i in range(1, 13)))
        with ThreadPoolExecutor(6) as workers:
            batches = [workers.submit(queue.claim_batch, self.key, 86400, 4, lab=True)
                       for _ in range(2)]
            owners = list(workers.map(lambda _: self.claim(), range(4)))
            for batch in batches:
                owners.extend(batch.result())
        self.assertEqual({t.series for t in owners}, set(range(12)))
        tokens = [t.token for t in owners]
        self.assertEqual(len(set(tokens)), 12)
        renewed = report_db.transaction(lambda db: queue.renew_batch(db, self.key, tokens))
        self.assertEqual(renewed, set(tokens))

    def test_batch_replay_after_lost_commit(self):
        self.seed(*(example(i) for i in range(1, 5)))
        transaction = report_db.transaction

        def replay(take, **options):
            first = transaction(take, **options)
            second = transaction(take, **options)
            self.assertCountEqual(first, second)
            return second

        with patch("report_db.transaction", side_effect=replay):
            batch = queue.claim_batch(self.key, 86400, 3, lab=True)
        self.assertEqual(len(batch), 3)
        self.assertEqual(self.admin.execute(
            "SELECT sum(attempts) FROM mi300x.task WHERE run_key=%s", (self.key,)).fetchone()[0], 3)

    def test_tail_and_exhausted(self):
        self.seed(example())
        task = self.claim()
        report_db.transaction(lambda db: queue.defer(db, self.key, task))
        self.assertIsNone(self.claim(False))
        for i in range(queue.MAX_ATTEMPTS):
            current = self.claim()
            self.assertEqual(current.index, 1)
            self.admin.execute("UPDATE mi300x.task SET lease=now() WHERE token=%s", (current.token,))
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
        self.assertEqual(counts, {"queued": 3, "running": 3})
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

    def test_handoff_priority_and_live_lease(self):
        self.seed(example(), example(2))
        hosted = self.claim(False)
        row = self.selected[hosted.series]
        with patch("pool_worker.prepare", return_value=("binary", {})), \
                patch("workflow.run_case", return_value={"status": "timeout"}), \
                tempfile.TemporaryDirectory() as tmp:
            self.assertFalse(pool_worker.process(self.key, hosted, row, {}, Path(tmp),
                                                  time.monotonic()+1200))
        self.assertEqual(report_db.transaction(lambda db: queue.summary(db, self.key))[1], 1)
        lab = queue.claim(self.key, 86400, lab=True)
        self.assertEqual(lab.series, hosted.series)
        self.assertNotEqual(self.claim().series, lab.series)
        counts, _ = report_db.transaction(lambda db: queue.summary(db, self.key, final=True))
        self.assertEqual(counts["running"], 2)
        self.assertEqual(counts["state"], "running")
        self.assertTrue(report_db.transaction(lambda db: queue.heartbeat(db, self.key, lab)))
        self.admin.execute("UPDATE mi300x.task SET lease=now() WHERE token=%s", (lab.token,))
        self.assertIsNone(self.claim())
        self.admin.execute("UPDATE mi300x.pool SET deadline=now() WHERE run_key=%s", (self.key,))
        replacement = queue.claim(self.key, 86400, lab=True)
        self.assertEqual(lab.series, replacement.series)
        self.assertFalse(self.finish(lab))
        self.assertTrue(self.finish(replacement, "timeout"))
        self.assertIsNotNone(queue.claim(self.key, 86400, lab=True).cause)

    def test_lab_after_hosted_deadline(self):
        self.seed(example(sizes=(1,)), example(2, sizes=(1,)))
        self.admin.execute("UPDATE mi300x.pool SET deadline=now() WHERE run_key=%s", (self.key,))
        self.assertIsNone(self.claim())
        args = unittest.mock.Mock(max_concurrency=2, timeout_hours=24, poll_seconds=0.01,
                                  run_key=self.key)
        with patch("workflow.read_reference", return_value={"series": list(self.selected.values())}), \
                patch("lab_worker.capacity", return_value=True), \
                patch("pool_worker.prepare", return_value=("binary", {})), \
                patch("workflow.run_case", return_value={"status": "failed", "reason": "test"}) as run:
            lab_worker.run(args, None, Event())
            self.assertEqual(run.call_count, 2)
            for call in run.call_args_list:
                self.assertTrue(86390 < call.args[3] <= 86400)
        self.assertTrue(lab_worker.drained(self.key))

    def test_lab_setup_failure_stops_before_retry(self):
        self.seed(example())
        args = unittest.mock.Mock(max_concurrency=2, timeout_hours=24, poll_seconds=0.01,
                                  run_key=self.key)
        with patch("workflow.read_reference", return_value={"series": list(self.selected.values())}), \
                patch("lab_worker.capacity", return_value=True), \
                patch("pool_worker.prepare", side_effect=FileNotFoundError("missing go")) as prepare:
            with self.assertRaises(FileNotFoundError):
                lab_worker.run(args, None, Event())
            prepare.assert_called_once()
        self.assertEqual(self.admin.execute("""
            SELECT attempts, lease, outcome FROM mi300x.task WHERE run_key=%s ORDER BY position
        """, (self.key,)).fetchall(), [(1, None, None), (0, None, None)])
        self.assertEqual(self.claim().position, 0)

    def test_exhausted_with_lab_work_stays_open(self):
        self.seed(example(), example(2))
        broken = self.claim()
        self.admin.execute("UPDATE mi300x.task SET attempts=%s,lease=now() WHERE token=%s",
                           (queue.MAX_ATTEMPTS, broken.token))
        hosted = self.claim()
        report_db.transaction(lambda db: queue.defer(db, self.key, hosted, lab_only=True))
        self.assertFalse(lab_worker.drained(self.key))
        lab = queue.claim(self.key, 86400, lab=True)
        self.assertFalse(lab_worker.drained(self.key))
        self.assertTrue(self.finish(lab))
        self.assertTrue(self.finish(self.claim()))
        with self.assertRaises(RuntimeError):
            lab_worker.drained(self.key)
        self.assertTrue(self.admin.execute("SELECT closed FROM mi300x.pool WHERE run_key=%s",
                                          (self.key,)).fetchone()[0])

    def test_drain_during_claim_refunds_unstarted_slot(self):
        self.seed(example())
        args = unittest.mock.Mock(max_concurrency=1, timeout_hours=24, poll_seconds=0.01,
                                  run_key=self.key)
        stop = Event()

        # Set the drain signal after the database granted ownership.
        claim = queue.claim

        def race(*args, **kwargs):
            task = claim(*args, **kwargs)
            stop.set()
            return task

        with patch("workflow.read_reference", return_value={"series": list(self.selected.values())}), \
                patch("lab_worker.capacity", return_value=True), \
                patch("pool_db.claim", side_effect=race), patch("pool_worker.process") as execute:
            lab_worker.run(args, None, stop)
            execute.assert_not_called()
        self.assertEqual(self.admin.execute("""
            SELECT attempts, lease FROM mi300x.task WHERE run_key=%s AND position=0
        """, (self.key,)).fetchone(), (0, None))

    def test_lab_external_signal_refund(self):
        self.seed(example())
        args = unittest.mock.Mock(max_concurrency=1, timeout_hours=24, poll_seconds=0.01,
                                  run_key=self.key)
        with tempfile.TemporaryDirectory() as tmp:
            binary = Path(tmp)/"killed"
            binary.write_text("#!/bin/sh\nkill -TERM $$\n")
            binary.chmod(0o755)
            with patch("workflow.read_reference", return_value={"series": list(self.selected.values())}), \
                    patch("lab_worker.capacity", return_value=True), \
                    patch("pool_worker.prepare", return_value=(binary, {})), \
                    patch("pool_db.finish") as finish:
                stop = Event()
                lab_worker.run(args, None, stop)
                self.assertTrue(stop.is_set())
                finish.assert_not_called()
        self.assertEqual(self.admin.execute("""
            SELECT attempts, lease, outcome, ready_at IS NOT NULL
            FROM mi300x.task WHERE run_key=%s ORDER BY position
        """, (self.key,)).fetchall(), [(0, None, None, True), (0, None, None, False)])
        self.assertEqual(self.claim().position, 0)
