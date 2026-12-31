"""Release coverage and trace integrity for L2 placement."""

import csv
import gzip
import json
from statistics import median
import unittest

from build_l2_placement_reference import (
    BENCHMARK, COHORTS, COUNTS, DISPATCHES, REFERENCE, SAMPLE, build_reference, collect,
)
from workflow import matrix_batches, matrix_jobs, read_reference, reference_paths


class PlacementTests(unittest.TestCase):
    def test_rebuild(self):
        with gzip.open(REFERENCE, "rt") as source:
            data = json.load(source)
        self.assertEqual(build_reference(data["benchmark_revision"]), data)

    def test_invalid_trace(self):
        with gzip.open(DISPATCHES, "rt") as source:
            rows = list(csv.DictReader(source))
        for changes, problem in (
            (dict(slot=32), "slot"), (dict(va="1"), "VA"), (dict(ns=0), "duration"),
            (dict(steps=32769), "dispatch"), (dict(kernel="l2_index_scout"), "dispatch"),
            (dict(slot=(int(rows[0]["slot"]) + 1) % 32), "slot"),
        ):
            with self.subTest(changes), self.assertRaisesRegex(ValueError, problem):
                collect([dict(rows[0], **changes), *rows[1:]])
        with self.assertRaisesRegex(ValueError, "duplicate"):
            collect([*rows, rows[0]])
        with self.assertRaisesRegex(ValueError, "seven traces"):
            collect(rows[1:])

    def test_placement_plan(self):
        reference = read_reference(reference_paths("v1.2"))
        seen = []
        for batch in matrix_batches(matrix_jobs(reference, None)):
            for job in batch["jobs"]:
                for index in job["series"].split():
                    row = reference["series"][int(index)]
                    if row["benchmark"] != BENCHMARK:
                        continue
                    self.assertEqual((job["sample"], row["axis"]), (SAMPLE, "base_count"))
                    p = row["parameters"]
                    layout, placement = p["layout"], p["placement"]
                    anchor = next(c for c in row["cases"] if c["x"] == 128)
                    times = anchor["measured_ns"]
                    self.assertEqual(times[row["replay_rep"] - 1], median(times))
                    slot = row["measured_slots"][row["replay_rep"] - 1]
                    for case in row["cases"]:
                        seen.append((layout, placement, case["x"]))
                        self.assertEqual(case["args"], ["-pattern=xor", f"-layout={layout}",
                                                        f"-base-count={case['x']}", f"-placement={placement}",
                                                        f"-slot={slot}"])
                        self.assertEqual(case["launches"], [[SAMPLE, 1, 1, 1, 1, 1, 1, median(case["measured_ns"])]])
        self.assertCountEqual(seen, [(*group, n) for group in COHORTS for n in COUNTS])
