"""Timed-out inference keeps only committed, correctly ordered kernel timings."""

from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

from workflow import case_points, run_case


SHAPE = [128, 1, 1, 64, 1, 1]
SERIES = {"kind": "full", "benchmark": "tinystories_inference", "parameters": {},
          "kernel_symbols": {"a": "one", "b": "two"}}
CASE = {"args": ["-flush-kernel-dispatches"], "x": 260000,
        "launches": [[name, *SHAPE, 567] for name in ("one", "two", "one")]}
SIM = [["a", *SHAPE, 110], ["b", *SHAPE, 220], ["a", *SHAPE, 330]]


class DispatchTimeoutTest(unittest.TestCase):
    def test_interrupted_transaction(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            script = root / "simulate.py"
            script.write_text("""
import sqlite3
import time
db = sqlite3.connect('timing.sqlite3')
db.execute('PRAGMA cache_size=1')
db.execute('CREATE TABLE mgpusim_kernel_dispatches (TaskID, Location, Kernel, GridX, GridY, GridZ, GroupX, GroupY, GroupZ, StartPS, EndPS)')
db.execute("INSERT INTO mgpusim_kernel_dispatches VALUES(1,'gpu','a',128,1,1,64,1,1,1000,111000)")
db.commit()
for i in range(1000):
    db.execute("INSERT INTO mgpusim_kernel_dispatches VALUES(2,'gpu','b',128,1,1,64,1,1,111500,331500)")
time.sleep(60)
""")
            with patch("workflow.COMMON", [str(script)]):
                result = run_case(Path(sys.executable), CASE, root / "case", 1.5)
        self.assertEqual(result["status"], "timeout")
        points = case_points(SERIES, CASE, result)
        self.assertEqual([p["values"]["mgpusim"] for p in points], [110, None, None])
        self.assertTrue(all(p["statuses"]["mgpusim"]["state"] == "timeout" for p in points))
        self.assertEqual([p["launch"]["index"] for p in points], [1, 1, 2])

    def test_first_mismatch_stops_pairing(self):
        for middle in (SIM[0], ["b", 64, *SHAPE[1:], 220], ["b", *SHAPE, 0], ["b", *SHAPE, float("nan")]):
            result = dict(status="timeout", reason="expired", launches=[SIM[0], middle, SIM[2]])
            points = case_points(SERIES, CASE, result)
            self.assertEqual([p["values"]["mgpusim"] for p in points], [110, None, None])
            result["status"] = "complete"
            self.assertTrue(all(p["values"]["mgpusim"] is None for p in case_points(SERIES, CASE, result)))

    def test_all_dispatches_done_but_verification_timed_out(self):
        result = dict(status="timeout", reason="expired", launches=SIM)
        points = case_points(SERIES, CASE, result)
        self.assertEqual([p["values"]["mgpusim"] for p in points], [110, 220, 330])
        self.assertTrue(all(p["statuses"]["mgpusim"]["state"] == "timeout" for p in points))

    def test_extra_dispatch_cannot_create_a_program_sum(self):
        result = dict(status="timeout", reason="expired", launches=SIM + SIM[:1])
        self.assertTrue(all(p["values"]["mgpusim"] is None for p in case_points(SERIES, CASE, result)))

    def test_other_samples_still_require_all_dispatches(self):
        result = dict(status="timeout", reason="expired", launches=SIM[:1])
        points = case_points(SERIES, dict(CASE, args=[]), result)
        self.assertTrue(all(p["values"]["mgpusim"] is None for p in points))
