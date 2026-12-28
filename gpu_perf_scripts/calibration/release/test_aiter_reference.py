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
    sizes = {
        "aiter_rmsnorm": (16, 544), "aiter_rope": (4, 84), "aiter_silu_and_mul": (4, 84),
        "aiter_flash_attention": (2, 36), "aiter_paged_attention": (2, 48),
        "aiter_per_token_quant": (6, 72), "aiter_moe_topk": (2, 24),
    }

    @staticmethod
    def catalog(sample):
        return json.loads((directory(sample) / "kernels.json").read_text())

    def test_checked_in_dispatches(self):
        for sample, (_, _, axes) in SAMPLES.items():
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
            selected = {}
            for case in series["cases"]:
                key = (case["x"], *(series["parameters"][k] for k in axes))
                expected = signature(sample, key, kernels)
                (call,) = case["launches"]
                self.assertEqual(call[:-1], expected)
                selected[symbols[expected[0]]] = expected[0]
            self.assertEqual(series["kernel_symbols"], selected)

    def test_release_plan(self):
        self.assertEqual(set(SAMPLES), set(self.sizes))
        reference = read_reference(REFERENCES)
        captured = io.StringIO()
        with patch("workflow.report_db.dsn"), patch("workflow.report_db.open_run"), redirect_stdout(captured):
            plan(reference, Namespace(tag="test", run_id=1, version="test", revision="test", benchmark=None))
        batches = json.loads(captured.getvalue().split("batches=")[1])
        for sample, (_, axis, axes) in SAMPLES.items():
            with self.subTest(sample):
                self.check_jobs(sample, axis, axes, reference, batches)

    def check_jobs(self, sample, axis, axes, reference, batches):
        jobs = [job for batch in batches for job in batch["jobs"] if job["sample"] == sample]
        self.assertEqual(len(jobs), self.sizes[sample][0])
        keys = []
        for job in jobs:
            self.assertNotIn("part", job)
            (i,) = series_ids(job["series"])
            series = reference["series"][i]
            self.assertEqual((series["benchmark"], series["axis"], series["kind"]), (sample, axis, "library"))
            params = series["parameters"]
            names = {v: k for k, v in series["kernel_symbols"].items()}
            for case in series["cases"]:
                keys.append((case["x"], *(params[k] for k in axes)))
                self.assertEqual(case["args"], [f"-{axis}={case['x']}", *(f"-{k}={params[k]}" for k in axes)])
                self.assertEqual(case["repetitions"], 5)
                (call,) = case["launches"]
                self.assertGreater(call[-1], 0)
                sim = [names[call[0]], *call[1:-1], 300]
                result = dict(status="complete", timer="wave-clock-v1", launches=[sim])
                (point,) = case_points(series, case, result)
                self.assertEqual(point["values"], {"mi300x": call[-1], "mgpusim": 300})
                sim[0] += "_other"
                self.assertIsNone(case_points(series, case, result)[0]["values"]["mgpusim"])
        self.assertEqual(len(keys), self.sizes[sample][1])
        self.assertCountEqual(keys, configurations(sample))

    def test_builder(self):
        for sample, (_, axis, axes) in SAMPLES.items():
            with self.subTest(sample):
                self.check_builder(sample, axis, axes)

    def check_builder(self, sample, axis, axes):
        catalog = self.catalog(sample)
        kernels = kernel_names(sample, catalog)
        examples = []
        for key in configurations(sample):
            symbol, gx, gy, gz, tx, ty, tz = signature(sample, key, kernels)
            for rep in range(1, 8):
                examples.append(dict(zip((axis, *axes), key), kernel=symbol, launch=1, repetition=rep,
                                     grid=[gx, gy, gz], workgroup=[tx, ty, tz], start_ns=10, end_ns=20+rep))
        series = build_series(sample, reversed(examples), catalog)
        self.assertEqual(series[0]["cases"][0]["launches"][0][-1], 14)
        for change in [{"launch": 2}, {"end_ns": 9}, {"repetition": 8}, {"grid": [0, 1, 1]},
                       {"kernel": "unknown"}, {axis: 0}, {"repetition": 2}]:
            with self.subTest(change), self.assertRaises(ValueError):
                build_series(sample, [dict(examples[0], **change), *examples[1:]], catalog)
        with self.assertRaisesRegex(ValueError, "seven repetitions"):
            build_series(sample, examples[:-1], catalog)
