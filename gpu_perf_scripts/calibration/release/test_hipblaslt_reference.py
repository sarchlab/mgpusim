"""Keep all Tier 3 cases and all dispatches of one library call together."""

import gzip
import json
from pathlib import Path
import unittest
from unittest.mock import patch

from build_hipblaslt_reference import FIXED, MANIFEST, SAMPLE, build_series, configurations, validate_selection
from workflow import (
    BUDGET_SECONDS, REFERENCES, case_points, matrix_batches, matrix_jobs,
    read_reference, report_kernel_name, series_ids,
)


def fixture_rows():
    # Test data only, two dispatches per call.
    for size, *fixed in configurations():
        for rep in range(1, 8):
            for i in [1, 2]:
                yield dict(zip(FIXED, fixed), size=size, repetition=rep, launch=i, kernel=f"test_{i}",
                           start_ns=i*100, end_ns=i*100+rep*i, grid=[size, 1, 1], workgroup=[1, 1, 1])


class HipBLASLtTests(unittest.TestCase):
    def test_default_release_covers_every_case_once(self):
        reference = read_reference(REFERENCES)
        batches = matrix_batches(matrix_jobs(reference, None))
        jobs = [job for batch in batches for job in batch["jobs"] if job["sample"] == SAMPLE]
        self.assertEqual(len(jobs), 56)
        keys = []
        names = {}
        for job in jobs:
            self.assertNotIn("part", job)
            (i,) = series_ids(job["series"])
            row = reference["series"][i]
            self.assertEqual((row["kind"], row["benchmark"]), ("library", SAMPLE))
            for case in row["cases"]:
                keys.append((case["x"], *(row["parameters"][f] for f in FIXED)))
                (launch,) = case["launches"]
                name = launch[0]
                label = report_kernel_name(name)
                self.assertLessEqual(len(label.encode()), 200)
                self.assertEqual(names.setdefault(label, name), name)
        self.assertCountEqual(keys, configurations())

    def test_full_matching_before_compacting_the_report_key(self):
        name = "x" + "é" * 100
        self.assertEqual(report_kernel_name(name[:-1]), name[:-1])
        self.assertLessEqual(len(report_kernel_name(name).encode()), 200)
        row = {"benchmark": SAMPLE, "kind": "library", "parameters": {}}
        case = {"x": 64, "launches": [[name, 1, 1, 1, 1, 1, 1, 2000]]}
        result = {"status": "complete", "launches": [["sim", 1, 1, 1, 1, 1, 1, 1900]]}
        with patch("workflow.kernel_names", return_value={"sim": name}):
            (ok,) = case_points(row, case, result)
        with patch("workflow.kernel_names", return_value={"sim": name + "x"}):
            (mismatch,) = case_points(row, case, result)
        self.assertEqual((ok["group"], mismatch["group"]), ("full", "full"))
        self.assertEqual(ok["launch"], mismatch["launch"])
        self.assertEqual(ok["values"], {"mi300x": 2000, "mgpusim": 1900})
        self.assertIsNone(mismatch["values"]["mgpusim"])
        self.assertEqual(mismatch["statuses"]["mgpusim"]["state"], "unsupported")

    def test_measured_plan(self):
        with gzip.open(Path(__file__).with_name("mi300x-hipblaslt.json.gz")) as source:
            reference = json.load(source)
        series = reference["series"]
        validate_selection(series, reference["benchmark_revision"])
        jobs = matrix_jobs(reference, SAMPLE)
        self.assertEqual(len(jobs), 56)
        self.assertEqual(len(matrix_batches(jobs)), 1)
        self.assertEqual({job["series"] for job in jobs}, {str(i) for i in range(56)})
        for row in series:
            self.assertEqual(row["kind"], "library")
            for case in row["cases"]:
                self.assertEqual(case["repetitions"], 7)
                self.assertGreater(case["launches"][0][-1], 0)

    def test_matrix(self):
        series = build_series(fixture_rows())
        self.assertEqual(len(series), 56)
        jobs = matrix_jobs({"series": series}, None)
        self.assertEqual(len(jobs), 56)
        self.assertEqual(BUDGET_SECONDS, 19800)
        got = []
        for batch in matrix_batches(jobs):
            for job in batch["jobs"]:
                self.assertEqual(job["sample"], SAMPLE)
                row = series[int(job["series"])]
                p = row["parameters"]
                for case in row["cases"]:
                    size = case["x"]
                    got.append((size, *(p[name] for name in FIXED)))
                    self.assertIn(f"-batch-count={p['batch_count']}", case["args"])
                    self.assertEqual(case["launches"], [
                        ["test_1", size, 1, 1, 1, 1, 1, 4],
                        ["test_2", size, 1, 1, 1, 1, 1, 8],
                    ])
        self.assertEqual(len(got), 980)
        self.assertCountEqual(got, configurations())

    def test_matching_simulated_workload(self):
        with gzip.open(MANIFEST.with_name("solutions.json.gz")) as source:
            catalog = json.load(source)
        revision = catalog["gpu_benchmarks"]
        series = build_series(
            dict(s, repetition=rep, launch=1, start_ns=1, end_ns=2)
            for s in catalog["solutions"] for rep in range(1, 8)
        )
        validate_selection(series, revision)
        with self.assertRaisesRegex(ValueError, "revision"):
            validate_selection(series, "wrong")
        series[0]["cases"][0]["launches"][0][1] += 1
        with self.assertRaisesRegex(ValueError, "Dispatch differs"):
            validate_selection(series, revision)

    def test_reject_invalid_measurements(self):
        rows = list(fixture_rows())[:14]
        for patch, message in [
            ({"kernel": "other"}, "Changed kernel"),
            ({"launch": 2}, "Duplicate"),
            ({"workgroup": [0, 1, 1]}, "geometry"),
            ({"end_ns": 0}, "duration"),
            ({"repetition": 8}, "Unexpected"),
            ({"launch": 3}, "indices"),
        ]:
            with self.subTest(patch), self.assertRaisesRegex(ValueError, message):
                build_series([dict(rows[0], **patch), *rows[1:]])
        with self.assertRaisesRegex(ValueError, "seven repetitions"):
            build_series(rows[:-2])
