import csv
import gzip
import hashlib
import json
import unittest
from pathlib import Path

from build_xcd_line_handoff_reference import BENCHMARK, build
from workflow import REFERENCES

ROOT = Path(__file__).resolve().parent


class TestLineHandoffReference(unittest.TestCase):
    def test_default_reference_matches_complete_raw_collection(self):
        path = ROOT / "mi300x-xcd-line-handoff.json.gz"
        self.assertIn(path, REFERENCES)
        with gzip.open(path, "rt") as f:
            ref = json.load(f)
        obj = ROOT.parents[2] / "amd/benchmarks/microbench/xcdlinehandoff/xcd_line_handoff.hsaco"
        self.assertEqual(hashlib.sha256(obj.read_bytes()).hexdigest(), ref["object_sha256"])
        raw = ROOT / ref["raw_input"]["name"]
        self.assertEqual(hashlib.sha256(raw.read_bytes()).hexdigest(), ref["raw_input"]["sha256"])
        with gzip.open(raw, "rt") as f:
            rows = list(csv.DictReader(f))
        self.assertEqual(build(rows), ref["series"])
        self.assertEqual(6, len(ref["series"]))
        for s in ref["series"]:
            self.assertEqual(BENCHMARK, s["sample"])
            self.assertEqual(13, len(s["cases"]))
            for case in s["cases"]:
                self.assertEqual(7, case["repetitions"])
                self.assertEqual(["xcd_line_producer", "xcd_line_consumer"], [r[0] for r in case["launches"]])
        with self.assertRaisesRegex(ValueError, "missing"):
            build(rows[:-1])
        with self.assertRaisesRegex(ValueError, "duplicate"):
            build([*rows, rows[0]])
        broken = [dict(row) for row in rows]
        broken[0]["queue_id"] += ".different"
        with self.assertRaisesRegex(ValueError, "unpaired"):
            build(broken)
