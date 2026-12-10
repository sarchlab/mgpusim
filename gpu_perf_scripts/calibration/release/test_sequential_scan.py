from contextlib import redirect_stdout
import csv
import hashlib
import io
import gzip
import json
from pathlib import Path
import unittest

from build_sequential_scan_reference import CONDITIONS, GEOMETRY, READ, SIZES, SAMPLE, build
from workflow import REFERENCES, case_points, matrix_jobs, read_reference, report_case


class SequentialScanTest(unittest.TestCase):
    def test_default_release_runs_all_sizes_histories_and_final_read(self):
        ref = read_reference(REFERENCES)
        jobs = [job for job in matrix_jobs(ref, "") if job["sample"] == SAMPLE]
        seen, case_ids = set(), set()
        for job in jobs:
            ids = job["series"].split()
            self.assertEqual(len(ids), 1)
            series = ref["series"][int(ids[0])]
            condition = series["parameters"]["condition"]
            for case in series["cases"]:
                key = condition, case["x"]
                self.assertNotIn(key, seen)
                seen.add(key)
                self.assertNotIn(case["case"], case_ids)
                case_ids.add(case["case"])
                self.assertEqual(case["args"], [f"-array-bytes={case['x']}", f"-condition={condition}"])
                prep = [[k, *GEOMETRY, 100] for k in CONDITIONS[condition]]
                target = [READ, *GEOMETRY, 333]
                point, = case_points(series, case, dict(status="complete", launches=prep + [target]))
                self.assertEqual(point["values"]["mgpusim"], 333)
                self.assertEqual(point["values"]["mi300x"], case["launches"][0][-1])
                if case["repetitions"] < 7:
                    self.assertIsNone(point["values"]["mi300x"])
                    self.assertIn("mi300x", point["statuses"])
                if prep:
                    missing, = case_points(series, case, dict(status="complete", launches=[target]))
                    self.assertIsNone(missing["values"]["mgpusim"])
        self.assertEqual(seen, {(c, n) for c in CONDITIONS for n in SIZES})
        self.assertEqual(len(seen), 156)

    def test_completed_simulation_reports_when_hardware_median_is_missing(self):
        series = build([])[0]
        case = series["cases"][0]
        result = dict(status="complete", launches=[[READ, *GEOMETRY, 333]])
        points = case_points(series, case, result)
        with redirect_stdout(io.StringIO()) as output:
            report_case(1, case, result, points, Path("unused.log"))
        self.assertEqual(output.getvalue().strip(), "series 1, x=4096: complete")

    def test_only_seven_repetitions_form_a_reference(self):
        rows = [dict(condition="after_h2d", size_bytes=4096, num_dwords=32, repetition=i, duration_ns=i)
                for i in range(1, 8)]
        self.assertIsNone(build(rows[:-1])[0]["cases"][0]["launches"][0][-1])
        self.assertEqual(build(rows)[0]["cases"][0]["launches"][0][-1], 4)
        with self.assertRaises(ValueError):
            build(rows + rows[:1])
        with self.assertRaises(ValueError):
            build([dict(rows[0], num_dwords=1024)])

    def test_checked_in_reference_rebuilds(self):
        directory = Path(__file__).parent
        for suffix in ("", "-controls"):
            with gzip.open(directory / f"mi300x-sequential-scan{suffix}.json.gz", "rt") as f:
                archive = json.load(f)
            rows = []
            if "raw_input" in archive:
                path = directory / archive["raw_input"]["name"]
                self.assertEqual(hashlib.sha256(path.read_bytes()).hexdigest(), archive["raw_input"]["sha256"])
                with gzip.open(path, "rt") as f:
                    rows = list(csv.DictReader(f))
            self.assertEqual(build(rows, controls=bool(suffix)), archive["series"])
