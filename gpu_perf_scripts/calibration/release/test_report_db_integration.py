"""Workflow writes against a real calibration-report database.

Skipped unless CALIBRATION_REPORT_TEST_DSN (the cr_ingest login) and
CALIBRATION_REPORT_TEST_ADMIN_DSN (a role that can read schema cr) point at a
database with the sarchlab/calibration-report migrations applied.
"""

import json
import os
import tempfile
import unittest
import uuid
from argparse import Namespace
from functools import partial
from pathlib import Path
from unittest.mock import patch

import psycopg

import report_db
from workflow import (
    HARDWARE_VALUE_NAME,
    SERIES_BUDGET_SKIP_REASON,
    finalize,
    plan,
    read_reference,
    reference_paths,
    run_series,
    sweep,
)

INGEST = os.environ.get("CALIBRATION_REPORT_TEST_DSN")
ADMIN = os.environ.get("CALIBRATION_REPORT_TEST_ADMIN_DSN")
SHAPE = [64, 64, 1, 16, 16, 1]
CFD_NAMES = [
    "copy_variables_kernel",
    "cfd_device::compute_step_factor_kernel",
    *("cfd_device::compute_flux_kernel", "cfd_device::rk_update_kernel") * 3,
] * 10


def example(block_size):
    return {
        "benchmark": "example",
        "kind": "micro",
        "sample": "example",
        "axis": "size",
        "parameters": {"block_size": block_size},
        "cases": [
            {"case": block_size * 10 + i, "x": i * 64, "launches": [["kernel(float*)", *SHAPE, 2000]]}
            for i in range(1, 4)
        ],
    }


REFERENCE = {
    "series": [
        example(16),
        example(32),
        {
            "benchmark": "altis_cfd",
            "kind": "full",
            "sample": "altis_cfd",
            "axis": "size",
            "parameters": {"block_size": 256},
            "cases": [
                {"case": 900 + i, "x": i * 500,
                 "launches": [[f"{name}(int)", *SHAPE, 1000 + j] for j, name in enumerate(CFD_NAMES)]}
                for i in range(1, 3)
            ],
        },
    ]
}
COMPLETE = {"status": "complete", "launches": [["kernel", *SHAPE, 1500]]}
CFD_COMPLETE = {
    "status": "complete",
    "launches": [[name.removeprefix("cfd_device::"), *SHAPE, 900] for name in CFD_NAMES],
}


def measured_strided_access_series():
    # Exercise the archived global dispatch symbol in this compatibility test.
    reference = read_reference(reference_paths("v1.2-original"))
    return [series for series in reference["series"] if series["benchmark"] == "strided_read"]


@unittest.skipUnless(INGEST and ADMIN, "needs CALIBRATION_REPORT_TEST_DSN and _ADMIN_DSN")
class DatabaseTest(unittest.TestCase):
    def setUp(self):
        for patcher in (
            patch.dict(os.environ, {"CALIBRATION_REPORT_DSN": INGEST}),
            # Plan and every sweep declare the same promoted parameter.
            patch.dict("workflow.PROMOTE", {"example": "block_size"}),
        ):
            patcher.start()
            self.addCleanup(patcher.stop)

    def query(self, sql, *params):
        with psycopg.connect(ADMIN) as connection:
            return connection.execute(sql, params).fetchall()

    def plan(self):
        tag = f"test-{uuid.uuid4().hex[:12]}"
        with patch("builtins.print") as output:
            plan(REFERENCE, Namespace(benchmark=None, tag=tag, run_id="1", version=tag,
                                      revision="sha"))
        lines = dict(c.args[0].split("=", 1) for c in output.call_args_list)
        self.assertEqual(lines["run_key"], f"mgpusim-mi300x-{tag}")
        batches = json.loads(lines["batches"])
        self.assertEqual([job["series"] for b in batches for job in b["jobs"]], ["0", "1", "2"])
        return lines["run_key"]

    def sweep(self, key, series, results):
        self.run_sweep(REFERENCE, key, series, results, key)

    def run_sweep(self, reference, key, series, results, version):
        results = iter(results)

        def run_case(binary, case, directory, remaining):
            directory.mkdir()
            return next(results)

        with (
            patch("workflow.run_case", side_effect=run_case),
            patch("builtins.print"),
            tempfile.TemporaryDirectory() as folder,
        ):
            sweep(reference, Namespace(series=series, part="all", binary=Path("sample"), output=Path(folder),
                                       run_key=key, version=version, revision="sha"))

    def finalize(self, key, result):
        with patch("builtins.print"):
            finalize(REFERENCE, Namespace(run_key=key, sweep_result=result))

    def values(self, key):
        """The number of stored points and of simulated values among them."""
        ((points, values),) = self.query(
            """SELECT count(DISTINCT o.point_id), count(o.value) FILTER (WHERE s.key = 'mgpusim')
               FROM cr.observations o JOIN cr.series s ON s.id = o.series_id
               JOIN cr.benchmarks b ON b.id = o.benchmark_id JOIN cr.runs r ON r.id = b.run_id
               WHERE r.key = %s""", key)
        return points, values

    def run_state(self, key):
        ((state, progress),) = self.query(
            "SELECT state, progress FROM cr.runs WHERE key = %s", key)
        return state, progress

    def test_live_run(self):
        key = self.plan()
        self.assertEqual(self.query("SELECT project_key FROM cr.runs WHERE key = %s", key),
                         [("mgpusim",)])
        state, progress = self.run_state(key)
        self.assertEqual((state, progress["total"], progress["queued"], progress["points"]),
                         ("running", 8, 8, 166))
        self.assertEqual(
            self.query("""SELECT b.key, array_agg(p.key ORDER BY p.ordinal) FROM cr.benchmarks b
                          JOIN cr.runs r ON r.id = b.run_id JOIN cr.params p ON p.benchmark_id = b.id
                          WHERE r.key = %s GROUP BY b.key ORDER BY b.key""", key),
            [("altis_cfd", ["size", "block_size"]), ("example", ["size", "block_size"])],
        )
        self.assertEqual(
            self.query("""SELECT b.key, b.promote FROM cr.benchmarks b JOIN cr.runs r ON r.id = b.run_id
                          WHERE r.key = %s ORDER BY b.key""", key),
            [("altis_cfd", None), ("example", "block_size")],
        )

        self.assertEqual(
            self.query("""SELECT g.key, g.name, g.headline FROM cr.groups g
                          JOIN cr.runs r ON r.id = g.run_id WHERE r.key = %s ORDER BY g.id""", key),
            [("micro", "Micro benchmarks", False), ("full", "Full benchmarks", True)],
        )

        timeout = {"status": "timeout", "reason": "Series budget expired during this configuration."}
        failed = {"status": "failed", "reason": "panic: " + "é" * 600}
        mismatch = {"status": "complete", "launches": [["other", *SHAPE, 1]]}
        self.sweep(key, [0, 1], [COMPLETE, mismatch, timeout, COMPLETE, failed, COMPLETE])
        self.sweep(key, [2], [CFD_COMPLETE, {"status": "complete", "launches": []}])
        self.assertEqual(self.run_state(key)[1], progress)  # Sweeps never write progress.
        self.finalize(key, "success")
        # The progress that plan declared stays; the stored points match it.
        self.assertEqual(self.run_state(key), ("completed", progress))
        self.assertEqual(self.values(key), (166, 83))
        rows = self.query(
            """SELECT b.key, count(DISTINCT pl.id), count(DISTINCT pt.id),
                      count(o.value) FILTER (WHERE s.key = 'mgpusim'),
                      array_agg(DISTINCT o.state) FILTER (WHERE o.state IS NOT NULL)
               FROM cr.runs r JOIN cr.benchmarks b ON b.run_id = r.id
               JOIN cr.plots pl ON pl.benchmark_id = b.id
               JOIN cr.points pt ON pt.plot_id = pl.id
               JOIN cr.observations o ON o.point_id = pt.id
               JOIN cr.series s ON s.id = o.series_id
               WHERE r.key = %s GROUP BY b.key ORDER BY b.key""", key)
        self.assertEqual(rows, [
            ("altis_cfd", 4, 160, 80, ["unsupported"]),
            ("example", 2, 6, 3, ["failed", "timeout", "unsupported"]),
        ])
        self.assertEqual(
            self.query(
                """SELECT DISTINCT b.key, g.key FROM cr.plots pl JOIN cr.runs r ON r.id = pl.run_id
                   JOIN cr.benchmarks b ON b.id = pl.benchmark_id
                   JOIN cr.groups g ON g.id = pl.group_id WHERE r.key = %s ORDER BY b.key""", key),
            [("altis_cfd", "full"), ("example", "micro")],
        )
        # One plot per kernel; each point is the k-th call of its kernel in its case.
        self.assertEqual(
            self.query(
                """SELECT b.key, pl.kernel, pl.params, count(*), min(pt.launch), max(pt.launch)
                   FROM cr.plots pl JOIN cr.runs r ON r.id = pl.run_id
                   JOIN cr.benchmarks b ON b.id = pl.benchmark_id
                   JOIN cr.points pt ON pt.plot_id = pl.id
                   WHERE r.key = %s GROUP BY b.key, pl.id ORDER BY b.key, pl.kernel, pl.id""", key),
            [
                ("altis_cfd", "cfd_device::compute_flux_kernel", {"block_size": 256}, 60, 1, 30),
                ("altis_cfd", "cfd_device::compute_step_factor_kernel", {"block_size": 256}, 20, 1, 10),
                ("altis_cfd", "cfd_device::rk_update_kernel", {"block_size": 256}, 60, 1, 30),
                ("altis_cfd", "copy_variables_kernel", {"block_size": 256}, 20, 1, 10),
                ("example", "kernel", {"block_size": 16}, 3, 1, 1),
                ("example", "kernel", {"block_size": 32}, 3, 1, 1),
            ],
        )
        # The long failure reason is stored truncated and printed whole in the log.
        ((reason,),) = self.query(
            """SELECT o.reason FROM cr.observations o JOIN cr.points pt ON pt.id = o.point_id
               JOIN cr.plots pl ON pl.id = pt.plot_id JOIN cr.runs r ON r.id = pl.run_id
               WHERE r.key = %s AND o.state = 'failed'""", key)
        self.assertLessEqual(len(reason.encode()), 1000)
        self.assertTrue(failed["reason"].startswith(reason[:-1]))

    def test_sparse_and_explicit_parameters_keep_separate_plots(self):
        # Same kernel, block size, scaling values and launch indices. Only
        # the later collection records which sweep produced its measurements.
        legacy, current = example(16), example(16)
        current["parameters"]["sweep"] = "cache_lines"
        reference = {"series": [legacy, current]}
        tag = f"test-{uuid.uuid4().hex[:12]}"
        with patch("builtins.print") as output:
            plan(reference, Namespace(benchmark=None, tag=tag, run_id="1", version=tag, revision="sha"))
        key = dict(c.args[0].split("=", 1) for c in output.call_args_list)["run_key"]
        for index in (0, 1):
            self.run_sweep(reference, key, [index], [COMPLETE] * 3, tag)
        self.finalize(key, "success")
        self.assertEqual(self.values(key), (6, 6))
        self.assertCountEqual(
            self.query("""SELECT pl.params FROM cr.plots pl JOIN cr.runs r ON r.id = pl.run_id
                          WHERE r.key = %s""", key),
            [({"block_size": 16, "sweep": "(unspecified)"},), ({"block_size": 16, "sweep": "cache_lines"},)],
        )

    def test_strided_access_pairs_historical_symbol(self):
        measured = measured_strided_access_series()
        # Replay actual global and buffer series in the same benchmark, including
        # a legacy source file with its former optional display name.
        global_series, buffer_series = (
            next(series for series in measured if series["parameters"]["load_mode"] == mode)
            for mode in ("global", "buffer")
        )
        reference = {"series": [global_series, {**buffer_series, "hardware": "MI300X VF kernel time (median)"}]}
        tag = f"test-{uuid.uuid4().hex[:12]}"
        with patch("builtins.print") as output:
            plan(reference, Namespace(benchmark="strided_read", tag=tag, run_id="1",
                                      version=tag, revision="test"))
        lines = dict(c.args[0].split("=", 1) for c in output.call_args_list)
        key = lines["run_key"]
        for index, series in enumerate(reference["series"]):
            simulations = []
            for case in series["cases"]:
                name, *shape, duration = case["launches"][0]
                self.assertEqual(name, "byte_load_coalescing" if index == 0 else "strided_access")
                simulations.append({"status": "complete", "launches": [["strided_access", *shape, duration + 1]]})
            self.run_sweep(reference, key, [index], simulations, tag)
        self.finalize(key, "success")
        self.assertEqual(self.values(key), (8, 8))
        counts = self.query(
            """SELECT s.key, s.name, count(o.value) FROM cr.observations o
               JOIN cr.series s ON s.id = o.series_id JOIN cr.points pt ON pt.id = o.point_id
               JOIN cr.plots pl ON pl.id = pt.plot_id JOIN cr.runs r ON r.id = pl.run_id
               WHERE r.key = %s GROUP BY s.key, s.name ORDER BY s.key""", key)
        self.assertEqual(counts, [("mgpusim", "MGPUSim kernel time", 8), ("mi300x", HARDWARE_VALUE_NAME, 8)])

    def test_rerun_reopens_a_failed_run(self):
        key = self.plan()
        self.sweep(key, [2], [CFD_COMPLETE] * 2)
        # The second series of a batch fails after its first case.
        with self.assertRaises(ZeroDivisionError):
            self.sweep(key, [0, 1], (COMPLETE if i < 4 else 1 // 0 for i in range(6)))
        self.assertEqual(self.values(key), (164, 164))
        self.finalize(key, "failure")
        state, progress = self.run_state(key)
        self.assertEqual((state, progress["points"]), ("failed", 166))

        # Re-running the failed job reopens the run and overwrites its points.
        self.sweep(key, [0, 1], [COMPLETE] * 6)
        self.assertEqual(self.run_state(key)[0], "running")
        self.finalize(key, "success")
        self.assertEqual(self.run_state(key)[0], "completed")
        self.assertEqual(self.values(key), (166, 166))

        # A completed run is terminal and the error is not retried.
        with self.assertRaises(psycopg.errors.ObjectNotInPrerequisiteState):
            self.sweep(key, [0], [COMPLETE] * 3)

    def test_a_batch_records_every_case_after_its_budget_expires(self):
        measured = measured_strided_access_series()
        reference = {"series": measured[:185]}
        tag = f"test-{uuid.uuid4().hex[:12]}"
        with patch("builtins.print") as output:
            plan(reference, Namespace(benchmark=None, tag=tag, run_id="1", version=tag, revision="sha"))
        key = dict(c.args[0].split("=", 1) for c in output.call_args_list)["run_key"]
        with patch("workflow.run_series", partial(run_series, budget=0)):
            self.run_sweep(reference, key, list(range(185)), [], tag)
        self.assertEqual(self.values(key), (740, 0))
        states = self.query(
            """SELECT o.state, o.symbol, o.reason, count(*) FROM cr.observations o
               JOIN cr.series s ON s.id = o.series_id JOIN cr.benchmarks b ON b.id = o.benchmark_id
               JOIN cr.runs r ON r.id = b.run_id WHERE r.key = %s AND s.key = 'mgpusim'
               GROUP BY 1, 2, 3""", key)
        self.assertEqual(states, [("unsupported", "↷", SERIES_BUDGET_SKIP_REASON, 740)])

    def test_a_stuck_statement_is_cancelled_as_retryable(self):
        with (
            patch.object(report_db, "STATEMENT_TIMEOUT", "SET LOCAL statement_timeout = '50ms'"),
            patch.object(report_db, "RETRY_SECONDS", 0),
            self.assertRaises(psycopg.errors.QueryCanceled) as caught,
        ):
            report_db.call("SELECT pg_sleep(5)")
        self.assertTrue(report_db.retryable(caught.exception))


if __name__ == "__main__":
    unittest.main()
