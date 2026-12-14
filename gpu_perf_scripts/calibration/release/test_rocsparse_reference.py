"""Check every pinned rocSPARSE selection in the default release matrix."""

import gzip
import json
from pathlib import Path
import unittest

from build_rocsparse_reference import FIXED, SAMPLE, configurations, validate_selection
from workflow import BASELINE_SOURCES, case_points, matrix_jobs


class RocSparseTest(unittest.TestCase):
    def test_release_cases(self):
        filename = "mi300x-rocsparse.json.gz"
        self.assertIn(filename, BASELINE_SOURCES["v1.2"])
        with gzip.open(Path(__file__).with_name(filename)) as source:
            data = json.load(source)
        rows, revision = data["series"], data["benchmark_revision"]
        self.assertEqual(len(rows), 8)
        self.assertEqual(len(matrix_jobs(data, None)), 8)
        validate_selection(rows, revision)
        copies = data["excluded_runtime"]["cases"]
        self.assertEqual(len(copies), 16)
        self.assertTrue(all(x["launch"][0] == "__amd_rocclr_copyBuffer" for x in copies))
        cases = []
        for row in rows:
            self.assertEqual((row["sample"], row["kind"], row["axis"]), (SAMPLE, "library", "size"))
            self.assertEqual(len(row["cases"]), 8 if row["parameters"]["rhs"] == 0 else 12)
            reverse = {trace: symbol for symbol, trace in row["kernel_symbols"].items()}
            for case in row["cases"]:
                self.assertEqual(case["repetitions"], 7)
                self.assertEqual(len(case["launches"]), 1)
                self.assertNotIn("__amd_rocclr_copyBuffer", case["launches"][0][0])
                cases.append((case["x"], *(row["parameters"][f] for f in FIXED)))
                args = [f"-{f.replace('_', '-')}={row['parameters'][f]}" for f in FIXED]
                self.assertEqual(case["args"], [f"-size={case['x']}", *args])
                sim = [[reverse[k], *dims, 123] for k, *dims, duration in case["launches"]]
                result = {"status": "complete", "launches": sim}
                points = case_points(row, case, result)
                for point, launch in zip(points, case["launches"], strict=True):
                    self.assertGreater(launch[-1], 0)
                    self.assertEqual(point["values"], {"mi300x": launch[-1], "mgpusim": 123})
        self.assertCountEqual(cases, configurations())
        rows[0]["cases"][0]["launches"][0][1] += 1
        with self.assertRaisesRegex(ValueError, "Dispatch differs"):
            validate_selection(rows, revision)
