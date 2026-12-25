"""The v1.2 release matrix must select each measured vector memory launch once."""

import gzip
from hashlib import sha256
from itertools import chain
import json
from pathlib import Path
from statistics import median
import unittest
from unittest.mock import patch

from build_wide_memory_reference import build_series, configurations, readings, source_bytes
from workflow import matrix_batches, matrix_jobs, read_reference, reference_paths


class WideMemoryReferenceTests(unittest.TestCase):
    def test_checked_in_traces_rebuild_release_observations(self):
        root = Path(__file__).parent
        with gzip.open(root / "mi300x-wide-memory.json.gz", "rt") as source:
            reference = json.load(source)
        streams = []
        for name in ("wide_reads", "wide_writes_and_sustained"):
            collection = reference["collections"][name]
            path = root / "wide-memory" / (collection["source"] + ".gz")
            self.assertEqual(sha256(source_bytes(path)).hexdigest(), collection["sha256"])
            streams.append(readings(path, name == "wide_reads"))
        self.assertEqual(build_series(chain(*streams)), reference["series"])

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

    def test_v12_plan_matches_native_geometry_and_repetitions(self):
        reference = read_reference(reference_paths("v1.2"))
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
