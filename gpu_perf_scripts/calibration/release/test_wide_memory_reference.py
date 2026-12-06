"""The default release matrix must select each measured vector memory launch once."""

from statistics import median
import unittest
from unittest.mock import patch

from build_wide_memory_reference import build_series, configurations
from workflow import REFERENCES, matrix_batches, matrix_jobs, read_reference


class WideMemoryReferenceTests(unittest.TestCase):
    def test_rejects_duplicate_or_incomplete_trace_repetitions(self):
        case = next(configurations())
        key, (_, _, _, symbol) = case
        columns = ("mode", "op", "width", "waves", "stride_B", "burst", "footprint", "count")
        rows = [dict(zip(columns, key, strict=True), repeat=i, ns=i, start_ns=100, end_ns=100+i, symbol=symbol)
                for i in range(1, 8)]
        for invalid in (rows[:-1], [*rows[:-1], rows[0]], [*rows[:-1], dict(rows[-1], end_ns=200)]):
            with self.subTest(last=invalid[-1]), patch("build_wide_memory_reference.configurations", return_value=[case]):
                with self.assertRaises(ValueError):
                    build_series(invalid)

    def test_default_plan_matches_native_geometry_and_repetitions(self):
        reference = read_reference(REFERENCES)
        expected = {
            (name, tuple(sorted(params.items())), key[-1]): symbol
            for key, (name, axis, params, symbol) in configurations()
        }
        seen = set()
        counts = {}
        for batch in matrix_batches(matrix_jobs(reference, None)):
            for job in batch["jobs"]:
                if job["sample"] not in {"wide_memory", "sustained_memory"}:
                    continue
                for series_id in job["series"].split():
                    series = reference["series"][int(series_id)]
                    sample, params = series["sample"], series["parameters"]
                    self.assertEqual(len(series["cases"]), 4)
                    counts[sample] = counts.get(sample, 0) + 1
                    for case in series["cases"]:
                        key = (sample, tuple(sorted(params.items())), case["x"])
                        self.assertNotIn(key, seen)
                        seen.add(key)
                        times = case["measured_ns"]
                        self.assertEqual(len(times), 7)
                        self.assertTrue(all(type(t) is int and t > 0 for t in times))
                        threads = params["num_waves"] * 64
                        self.assertEqual(case["launches"],
                                         [[expected[key], threads, 1, 1, threads, 1, 1, median(times)]])
                        values = {**params, series["axis"]: case["x"]}
                        self.assertCountEqual(case["args"], [f"-{k.replace('_', '-')}={v}" for k, v in values.items()])
        self.assertEqual(seen, set(expected))
        self.assertEqual(counts, {"wide_memory": 140, "sustained_memory": 120})
