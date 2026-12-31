"""The L2 probe's hardware reference, embedded kernel and v1.2 release plan agree."""

import gzip
import json
from statistics import median
import unittest

from build_l2_index_probe_reference import (
    REFERENCE, ROOT, SAMPLE, build_reference, build_series, configurations, expected,
)
from workflow import matrix_batches, matrix_jobs, read_reference, reference_paths


class ProbeTests(unittest.TestCase):
    def test_checked_in_traces_rebuild_reference(self):
        with gzip.open(REFERENCE, "rt") as source:
            data = json.load(source)
        self.assertEqual(build_reference(data["benchmark_revision"]), data)

    def test_reject_invalid_trace(self):
        row = dict(pattern="xor", layout="single", base_count=17, steps=2049, start=0, last=2377728,
                   checksum=28534784, kernel=SAMPLE, grid_x=1, workgroup_x=1, repetition=1,
                   start_ns=100, end_ns=900, ns=800)
        self.assertEqual(expected("xor", "single", 17), (2049, 0, 2377728, 28534784))
        with self.assertRaisesRegex(ValueError, "duplicate"):
            build_series([row, row])
        with self.assertRaisesRegex(ValueError, "seven traces"):
            build_series([row])
        for invalid, problem in (dict(checksum=0), "walk"), (dict(ns=1), "duration"), (dict(grid_x=2), "dispatch"):
            with self.subTest(invalid), self.assertRaisesRegex(ValueError, problem):
                build_series([dict(row, **invalid)])

    def test_v12_plan(self):
        self.assertTrue((ROOT.parents[2] / "amd/samples" / SAMPLE / "main.go").is_file())
        reference = read_reference(reference_paths("v1.2"))
        seen = []
        for batch in matrix_batches(matrix_jobs(reference, None)):
            for job in batch["jobs"]:
                if job["sample"] != SAMPLE:
                    continue
                for index in job["series"].split():
                    row = reference["series"][int(index)]
                    if row["benchmark"] != SAMPLE:
                        continue
                    self.assertEqual((row["axis"], len(row["cases"])), ("base_count", 24))
                    p = row["parameters"]
                    for case in row["cases"]:
                        pattern, layout, count = p["pattern"], p["layout"], case["x"]
                        seen.append((pattern, layout, count))
                        self.assertEqual(case["args"], [f"-pattern={pattern}", f"-layout={layout}",
                                                        f"-base-count={count}"])
                        times = case["measured_ns"]
                        self.assertEqual(len(times), 7)
                        self.assertEqual(case["launches"], [[SAMPLE, 1, 1, 1, 1, 1, 1, median(times)]])
        self.assertCountEqual(seen, configurations())
