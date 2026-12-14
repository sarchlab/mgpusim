"""Default release coverage, dispatch identity and measured timing checks."""

from argparse import Namespace
from contextlib import redirect_stdout
import gzip
from hashlib import sha256
import io
import json
from pathlib import Path
import unittest
from unittest.mock import patch

from build_aiter_rmsnorm_reference import CATALOG, FIXED, PARAMS, SAMPLE, build_series, configurations, signature
from workflow import REFERENCES, case_points, plan, read_reference, series_ids


class RMSNormTests(unittest.TestCase):
    def test_checked_in_dispatches(self):
        source = Path(__file__).with_name("mi300x-aiter-rmsnorm.json.gz")
        with gzip.open(source, "rt") as stream:
            data = json.load(stream)
        catalog = json.loads(CATALOG.read_text())
        self.assertEqual(data["object_sha256"], catalog["sha256"])
        self.assertEqual(data["benchmark_revision"], catalog["gpu_benchmarks"])
        self.assertEqual(data["manifest_sha256"], sha256(PARAMS.read_bytes()).hexdigest())
        symbols = {k["trace"]: k["symbol"] for k in catalog["kernels"]}
        kernels = {(k["dtype"], k["mode"], k["width"]): k["trace"] for k in catalog["kernels"]}
        for series in data["series"]:
            for case in series["cases"]:
                key = (case["x"], *(series["parameters"][k] for k in FIXED))
                expected = signature(key, kernels)
                (call,) = case["launches"]
                self.assertEqual(call[:-1], expected)
                self.assertEqual(series["kernel_symbols"], {symbols[expected[0]]: expected[0]})

    def test_release_plan(self):
        reference = read_reference(REFERENCES)
        captured = io.StringIO()
        with patch("workflow.report_db.dsn"), patch("workflow.report_db.open_run"), redirect_stdout(captured):
            plan(reference, Namespace(tag="test", run_id=1, version="test", revision="test", benchmark=None))
        batches = json.loads(captured.getvalue().split("batches=")[1])
        jobs = [job for batch in batches for job in batch["jobs"] if job["sample"] == SAMPLE]
        self.assertEqual(len(jobs), 16)
        keys = []
        for job in jobs:
            self.assertNotIn("part", job)
            (i,) = series_ids(job["series"])
            series = reference["series"][i]
            self.assertEqual((series["benchmark"], series["axis"], series["kind"]), (SAMPLE, "rows", "library"))
            params = series["parameters"]
            (symbol,) = series["kernel_symbols"]
            for case in series["cases"]:
                keys.append((case["x"], *(params[k] for k in FIXED)))
                self.assertEqual(case["args"], [f"-rows={case['x']}", *(f"-{k}={params[k]}" for k in FIXED)])
                self.assertEqual(case["repetitions"], 7)
                (call,) = case["launches"]
                self.assertGreater(call[-1], 0)
                sim = [symbol, *call[1:-1], 300]
                result = dict(status="complete", launches=[sim])
                (point,) = case_points(series, case, result)
                self.assertEqual(point["values"], {"mi300x": call[-1], "mgpusim": 300})
                sim[0] += "_other"
                self.assertIsNone(case_points(series, case, result)[0]["values"]["mgpusim"])
        self.assertEqual(len(keys), 544)
        self.assertCountEqual(keys, configurations())

    def test_builder(self):
        catalog = json.loads(CATALOG.read_text())
        kernels = {(k["dtype"], k["mode"], k["width"]): k["trace"] for k in catalog["kernels"]}
        examples = []
        for key in configurations():
            symbol, gx, gy, gz, tx, ty, tz = signature(key, kernels)
            for rep in range(1, 8):
                examples.append(dict(zip(FIXED, key[1:]), rows=key[0], kernel=symbol, launch=1, repetition=rep,
                                     grid=[gx, gy, gz], workgroup=[tx, ty, tz], start_ns=10, end_ns=20+rep))
        series = build_series(reversed(examples), catalog)
        self.assertEqual(series[0]["cases"][0]["launches"][0][-1], 14)
        for change in [{"launch": 2}, {"end_ns": 9}, {"repetition": 8}, {"grid": [0, 1, 1]},
                       {"kernel": "unknown"}, {"rows": 0}, {"repetition": 2}]:
            with self.subTest(change), self.assertRaises(ValueError):
                build_series([dict(examples[0], **change), *examples[1:]], catalog)
        with self.assertRaisesRegex(ValueError, "seven repetitions"):
            build_series(examples[:-1], catalog)
