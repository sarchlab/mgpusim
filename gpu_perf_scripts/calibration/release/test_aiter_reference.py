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

from build_aiter_reference import SAMPLES, build_series, configurations, directory, kernel_names, signature
from workflow import REFERENCES, case_points, plan, read_reference, series_ids


class AITERTests(unittest.TestCase):
    def setUp(self):
        self.assertEqual(set(SAMPLES), {"aiter_rmsnorm", "aiter_rope", "aiter_silu_and_mul"})

    @staticmethod
    def catalog(sample):
        return json.loads((directory(sample) / "kernels.json").read_text())

    def test_checked_in_dispatches(self):
        for sample, (_, axes) in SAMPLES.items():
            with self.subTest(sample):
                self.check_dispatches(sample, axes)

    def check_dispatches(self, sample, axes):
        source = Path(__file__).with_name("mi300x-" + sample.replace("_", "-") + ".json.gz")
        with gzip.open(source, "rt") as stream:
            data = json.load(stream)
        catalog = self.catalog(sample)
        self.assertEqual(data["object_sha256"], catalog["sha256"])
        self.assertEqual(data["benchmark_revision"], catalog["gpu_benchmarks"])
        self.assertEqual(data["manifest_sha256"], sha256((directory(sample) / "params.json").read_bytes()).hexdigest())
        symbols = {k["trace"]: k["symbol"] for k in catalog["kernels"]}
        kernels = kernel_names(sample, catalog)
        for series in data["series"]:
            for case in series["cases"]:
                key = (case["x"], *(series["parameters"][k] for k in axes))
                expected = signature(sample, key, kernels)
                (call,) = case["launches"]
                self.assertEqual(call[:-1], expected)
                self.assertEqual(series["kernel_symbols"], {symbols[expected[0]]: expected[0]})

    def test_release_plan(self):
        reference = read_reference(REFERENCES)
        captured = io.StringIO()
        with patch("workflow.report_db.dsn"), patch("workflow.report_db.open_run"), redirect_stdout(captured):
            plan(reference, Namespace(tag="test", run_id=1, version="test", revision="test", benchmark=None))
        batches = json.loads(captured.getvalue().split("batches=")[1])
        for sample, (_, axes) in SAMPLES.items():
            with self.subTest(sample):
                self.check_jobs(sample, axes, reference, batches)

    def check_jobs(self, sample, axes, reference, batches):
        jobs = [job for batch in batches for job in batch["jobs"] if job["sample"] == sample]
        self.assertEqual(len(jobs), 16 if sample == "aiter_rmsnorm" else 4)
        keys = []
        for job in jobs:
            self.assertNotIn("part", job)
            (i,) = series_ids(job["series"])
            series = reference["series"][i]
            self.assertEqual((series["benchmark"], series["axis"], series["kind"]), (sample, "rows", "library"))
            params = series["parameters"]
            (symbol,) = series["kernel_symbols"]
            for case in series["cases"]:
                keys.append((case["x"], *(params[k] for k in axes)))
                self.assertEqual(case["args"], [f"-rows={case['x']}", *(f"-{k}={params[k]}" for k in axes)])
                self.assertEqual(case["repetitions"], 7)
                (call,) = case["launches"]
                self.assertGreater(call[-1], 0)
                sim = [symbol, *call[1:-1], 300]
                result = dict(status="complete", launches=[sim])
                (point,) = case_points(series, case, result)
                self.assertEqual(point["values"], {"mi300x": call[-1], "mgpusim": 300})
                sim[0] += "_other"
                self.assertIsNone(case_points(series, case, result)[0]["values"]["mgpusim"])
        self.assertEqual(len(keys), 544 if sample == "aiter_rmsnorm" else 84)
        self.assertCountEqual(keys, configurations(sample))

    def test_builder(self):
        for sample, (_, axes) in SAMPLES.items():
            with self.subTest(sample):
                self.check_builder(sample, axes)

    def check_builder(self, sample, axes):
        catalog = self.catalog(sample)
        kernels = kernel_names(sample, catalog)
        examples = []
        for key in configurations(sample):
            symbol, gx, gy, gz, tx, ty, tz = signature(sample, key, kernels)
            for rep in range(1, 8):
                examples.append(dict(zip(axes, key[1:]), rows=key[0], kernel=symbol, launch=1, repetition=rep,
                                     grid=[gx, gy, gz], workgroup=[tx, ty, tz], start_ns=10, end_ns=20+rep))
        series = build_series(sample, reversed(examples), catalog)
        self.assertEqual(series[0]["cases"][0]["launches"][0][-1], 14)
        for change in [{"launch": 2}, {"end_ns": 9}, {"repetition": 8}, {"grid": [0, 1, 1]},
                       {"kernel": "unknown"}, {"rows": 0}, {"repetition": 2}]:
            with self.subTest(change), self.assertRaises(ValueError):
                build_series(sample, [dict(examples[0], **change), *examples[1:]], catalog)
        with self.assertRaisesRegex(ValueError, "seven repetitions"):
            build_series(sample, examples[:-1], catalog)
