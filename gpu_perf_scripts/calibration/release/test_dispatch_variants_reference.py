"""Exercise the measured launch controls through the release and pool planners."""

import csv
import gzip
from itertools import islice
import json
import unittest

import build_dispatch_variants_reference as capture
import pool_plan
import workflow


class DispatchVariantsTest(unittest.TestCase):
    def test_rebuild_verified_trace(self):
        with gzip.open(capture.REFERENCE, "rt") as src:
            reference = json.load(src)
        self.assertEqual(reference, capture.reference())
        self.assertEqual(reference["benchmark_revision"], "90129ba03eedbaa2922a16f465239742635d8d32")
        self.assertEqual(reference["provenance"]["hsaco"],
                         "d63b4533e9d72ad95b1b1be2c56c735f208ddebf83dcd31699090b683fc0f3e0")
        # The median total of the seven processes is 17,923 ns. The report
        # instead sums their per-position medians, including launch one.
        case = reference["series"][0]["cases"][1]
        self.assertEqual(sum(row[-1] for row in case["launches"]), 17561)
        self.assertEqual(case["launches"][0][-1], 1404)

    def test_trace_rejects_missing_duplicate_or_changed_launch(self):
        with gzip.open(capture.SOURCE, "rt") as src:
            rows = list(islice(csv.DictReader(src), 7 * 7, 7 * 7 + 16 * 7))
        self.assertEqual(len(capture.launches(iter(rows), 8, "bare", 16)), 16)
        for change in (dict(launch="1"), dict(dispatch_id="3"), dict(repetition="2"), dict(case="9"),
                       dict(variant="cp_end"), dict(grid_y="1"), dict(duration_ns="0"),
                       dict(start_ns=rows[0]["start_ns"],
                            duration_ns=str(int(rows[1]["end_ns"]) - int(rows[0]["start_ns"])))):
            with self.subTest(change=change), self.assertRaises(ValueError):
                capture.launches(iter([rows[0], dict(rows[1], **change), *rows[2:]]), 8, "bare", 16)
        with self.assertRaises(ValueError):
            capture.launches(iter(rows[:-1]), 8, "bare", 16)

    def test_default_mi300x_pool_and_report(self):
        ref = workflow.pool_reference("mgpusim-mi300x-test")
        selected = pool_plan.select(ref, "dispatch_variants")
        self.assertEqual(list(selected), list(range(10038, 10045)))
        existing = {c["case"] for i, s in enumerate(ref["series"]) if i not in selected for c in s["cases"]}
        tasks = list(pool_plan.tasks(selected))
        self.assertEqual((len(selected), len(tasks), workflow.point_count(selected.values())), (7, 28, 30583))
        self.assertEqual(len({task[3] for task in tasks}), 28)
        self.assertEqual(len({task[4] for task in tasks}), 7)
        self.assertEqual(len(workflow.matrix_jobs(ref, "dispatch_variants")), 7)
        definition = workflow.benchmark_definitions(selected.values())["dispatch_variants"]
        self.assertEqual(definition["scaling_param"], "launch_count")
        self.assertEqual(set(definition["params"]), {"variant", "launch_count", "block_side", "grid_side"})
        planned = {}
        for i, _, index, _, _, axes, _ in tasks:
            series = selected[i]
            case = series["cases"][index]
            variant = series["parameters"]["variant"]
            count = case["x"]
            self.assertEqual((series["sample"], series["kind"]), ("dispatch_variants", "micro"))
            self.assertEqual(series["parameters"], dict(variant=variant, grid_side=4, block_side=16))
            self.assertEqual(axes, [count])
            self.assertEqual(case["args"], [f"-variant={variant}", f"-launch-count={count}",
                                             "-grid-side=4", "-block-side=16"])
            self.assertNotIn(case["case"], existing)
            self.assertNotIn(case["case"], planned)
            planned[case["case"]] = (variant, count)
            trace = [[variant, 64, 64, 1, 16, 16, 1, n*10] for n in range(1, count + 1)]
            points = workflow.case_points(series, case, dict(status="complete", timer="wave-clock-v1", launches=trace))
            self.assertEqual([p["launch"]["index"] for p in points], list(range(1, count + 1)))
            self.assertEqual([p["values"]["mgpusim"] for p in points], list(range(10, 10*count + 1, 10)))
        self.assertEqual(planned, {2_500_000 + c["case"]: (c["parameters"]["variant"], c["x"])
                                   for c in capture.plan()})
        for version in ("v1.2", "v1.2-original"):
            self.assertNotIn(capture.REFERENCE, workflow.reference_paths(version))
        mi355x = workflow.pool_reference("mgpusim-mi355x-test")
        self.assertNotIn("dispatch_variants", {s["benchmark"] for s in mi355x["series"]})

    def test_reject_incomplete_or_mismatched_sequence(self):
        series = workflow.read_reference([capture.REFERENCE])["series"][0]
        case = series["cases"][1]
        trace = case["launches"]
        for bad in (trace[:-1], trace + [trace[0]], [*trace[:4], ["other", *trace[4][1:]], *trace[5:]],
                    [*trace[:4], ["bare", 32, *trace[4][2:]], *trace[5:]]):
            points = workflow.case_points(series, case, dict(status="complete", launches=bad))
            self.assertTrue(all(p["values"]["mgpusim"] is None and
                                p["statuses"]["mgpusim"]["state"] == "unsupported" for p in points))
