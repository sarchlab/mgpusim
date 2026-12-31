import csv
import gzip
import hashlib
import json
from itertools import product
import unittest
from pathlib import Path

from build_xcd_line_handoff_reference import BENCHMARK, CONSUMER_OPS, PAYLOAD_KIB, build
from workflow import REFERENCES, matrix_batches, matrix_jobs, read_reference, reference_paths

ROOT = Path(__file__).resolve().parent


class TestLineHandoffReference(unittest.TestCase):
    def test_v12_reference_matches_complete_raw_collection(self):
        path = ROOT / "mi300x-xcd-line-handoff-consumers.json.gz"
        self.assertIn(path, reference_paths("v1.2"))
        with gzip.open(path, "rt") as f:
            ref = json.load(f)
        obj = ROOT.parents[2] / "amd/benchmarks/microbench/xcdlinehandoff/xcd_line_handoff.hsaco"
        self.assertEqual(hashlib.sha256(obj.read_bytes()).hexdigest(), ref["simulator_object_sha256"])
        self.assertEqual(ref["object_sha256"], "a51546d177ba573b952c443de80571e3f3499b641c48df30094d4677b69d336f")
        raw = ROOT / ref["raw_input"]["name"]
        self.assertEqual(hashlib.sha256(raw.read_bytes()).hexdigest(), ref["raw_input"]["sha256"])
        with gzip.open(raw, "rt") as f:
            rows = list(csv.DictReader(f))
        self.assertEqual(build(rows), ref["series"])
        self.assertEqual(12, len(ref["series"]))
        for s in ref["series"]:
            self.assertEqual(BENCHMARK, s["sample"])
            self.assertEqual(13, len(s["cases"]))
            for case in s["cases"]:
                self.assertEqual(7, case["repetitions"])
                op = s["parameters"]["consumer_op"]
                name = "xcd_line_consumer_rmw" if op == "read_write" else "xcd_line_consumer"
                self.assertEqual(["xcd_line_producer", name], [r[0] for r in case["launches"]])
        mixed = [dict(row) for row in rows]
        rmw = next(r for r in mixed if r["consumer_op"] == "read_write" and r["kernel"] == "consumer")
        rmw["kernel_symbol"] = "xcd_line_consumer"
        with self.assertRaisesRegex(ValueError, "unexpected kernel symbol"):
            build(mixed)
        with self.assertRaisesRegex(ValueError, "missing"):
            build(rows[:-1])
        with self.assertRaisesRegex(ValueError, "duplicate"):
            build([*rows, rows[0]])
        broken = [dict(row) for row in rows]
        broken[0]["queue_id"] += ".different"
        with self.assertRaisesRegex(ValueError, "unpaired"):
            build(broken)

    def test_original_read_reference_remains_reproducible(self):
        old = ROOT / "mi300x-xcd-line-handoff.json.gz"
        self.assertNotIn(old, reference_paths("v1.2"))
        with gzip.open(old, "rt") as source:
            original = json.load(source)
        raw = ROOT / original["raw_input"]["name"]
        self.assertEqual(hashlib.sha256(raw.read_bytes()).hexdigest(), original["raw_input"]["sha256"])
        with gzip.open(raw, "rt") as source:
            self.assertEqual(build(csv.DictReader(source)), original["series"])

    def test_unfiltered_release_matrix_covers_both_consumers(self):
        reference = read_reference(REFERENCES)
        expected = set(product(CONSUMER_OPS, (1, 2, 4), ("same", "other"), PAYLOAD_KIB))
        planned = []
        for batch in matrix_batches(matrix_jobs(reference, None)):
            for job in batch["jobs"]:
                if job["sample"] != BENCHMARK:
                    continue
                for series_id in job["series"].split():
                    series = reference["series"][int(series_id)]
                    p = series["parameters"]
                    if p.get("pattern") == "block_handoff":
                        continue
                    for case in series["cases"]:
                        planned.append((p["consumer_op"], p["writers_per_line"], p["consumer_buffer"], case["x"]))
                        flags = {**p, series["axis"]: case["x"]}
                        self.assertCountEqual(case["args"], [f"-{k.replace('_', '-')}={v}" for k, v in flags.items()])
        self.assertCountEqual(planned, expected)
