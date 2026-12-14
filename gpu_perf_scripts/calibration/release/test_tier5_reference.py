"""Exercise the full inference grid without publishing or needing GPU measurements."""

from itertools import product
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from build_tier5_reference import FIRST_CASE, build_series, configurations
from prepare_tier5 import prepare
from workflow import (BUDGET_SECONDS, REFERENCES, case_points, matrix_batches, matrix_jobs,
                      read_reference, series_ids)

REVISION = "f" * 40
ARCHIVE = "a" * 64


def fixture(folder, cases):
    # Deliberately tiny unit-test traces. No reference file is created.
    for name in ("plans", "expected"):
        (folder / name).mkdir()
    launch = dict(kernel="fixture", trace="test", grid=[128, 1, 1], workgroup=[64, 1, 1])
    for c in cases:
        name = f'{c["id"]}.json'
        plan = dict(c, revision=REVISION, launches=[launch, launch])
        (folder / "plans" / name).write_text(json.dumps(plan))
        n = c["batch"] * c["generated"]
        output = dict(tokens=[0]*n, maxima=[1.0]*n)
        (folder / "expected" / name).write_text(json.dumps(output))
        for rep, i in product(range(1, 8), (1, 2)):
            yield dict(id=c["id"], repetition=rep, launch=i, start_ns=100*i, end_ns=100*i+rep,
                       kernel=launch["trace"], grid=launch["grid"], workgroup=launch["workgroup"], warmer_gap_ns=1)


class InferenceReferenceTest(unittest.TestCase):
    def test_series_and_unfiltered_job_expansion(self):
        cases = configurations()
        limits = {260000: 512, 15000000: 256, 42000000: 1024, 110000000: 1024,
                  135000000: 8192, 360000000: 8192}
        expected = {(m, p, b, c) for m, p, b, c in
                    product(limits, ("fp16", "bf16", "fp8"), (1, 4, 16, 64), (16, 64, 256, 1024))
                    if c <= limits[m]}
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            series = build_series(cases, fixture(folder, cases), folder, REVISION)
        reference = read_reference(REFERENCES)
        first = len(reference["series"])
        reference["series"].extend(series)
        batches = matrix_batches(matrix_jobs(reference, None))
        self.assertLess(len(json.dumps(batches, separators=(",", ":")).encode("utf-16-le")), 1024**2)
        jobs = [job for batch in batches for job in batch["jobs"] if max(series_ids(job["series"])) >= first]
        self.assertEqual(len(jobs), 96)
        self.assertEqual(BUDGET_SECONDS, 19800)
        seen = []
        for job in jobs:
            i, = series_ids(job["series"])
            row = reference["series"][i]
            self.assertEqual((row["kind"], row["axis"]), ("full", "model_size"))
            for c in row["cases"]:
                entry = cases[c["case"] - FIRST_CASE]
                m = c["x"]
                name = "tinystories_inference" if m <= 110000000 else "smollm2_inference"
                self.assertEqual((entry["benchmark"], row["benchmark"], job["sample"]), (name, name, name))
                p, b, context = [row["parameters"][k] for k in ("precision", "batch", "context")]
                seen.append((m, p, b, context))
                self.assertEqual(c["generated"], min(8, limits[m] - context + 1))
                self.assertEqual(c["args"][:4], [f"-model-size={m}", f"-precision={p}",
                                                 f"-batch={b}", f"-context={context}"])
                self.assertRegex(c["args"][4], r"^-plan-sha256=[a-f0-9]{64}$")
                self.assertRegex(c["args"][5], r"^-expected-sha256=[a-f0-9]{64}$")
                self.assertEqual(c["args"][6:], ["-flush-kernel-dispatches"])
                sim = [["fixture", *l[1:-1], 300] for l in c["launches"]]
                points = case_points(row, c, dict(status="complete", launches=sim))
                self.assertEqual([pt["values"] for pt in points], [{"mi300x": 4, "mgpusim": 300}]*2)
        self.assertEqual(len(seen), 264)
        self.assertCountEqual(seen, expected)

    def test_profiler_timestamps_do_not_reorder_dispatches(self):
        cases = configurations()[:1]
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            rows = list(fixture(folder, cases))
            for row in rows:
                if row["launch"] == 2:
                    row.update(start_ns=50, end_ns=62)
            series, = build_series(cases, rows, folder, REVISION)
            self.assertEqual([l[-1] for l in series["cases"][0]["launches"]], [4, 12])
            with self.assertRaises(ValueError):
                build_series(cases, [rows[1], rows[0], *rows[2:]], folder, REVISION)
            rows[1]["end_ns"] = rows[1]["start_ns"]
            with self.assertRaises(ValueError):
                build_series(cases, rows, folder, REVISION)

    def test_reject_wrong_collection(self):
        cases = configurations()[:1]
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            rows = list(fixture(folder, cases))
            for bad in (rows[:-1], rows + rows[:1], [dict(r, grid=[1,1,1]) for r in rows],
                        [dict(r, kernel="unexpected") for r in rows], [dict(r, warmer_gap_ns=-1) for r in rows]):
                with self.assertRaises(ValueError):
                    build_series(cases, bad, folder, REVISION)
            with self.assertRaises(ValueError):
                build_series(cases, rows, folder, "b"*40)
            (folder / "expected/0.json").write_text('{"tokens": [], "maxima": []}')
            with self.assertRaises(ValueError):
                build_series(cases, rows, folder, REVISION)

    def test_prepare_one_series(self):
        series = dict(cases=[dict(case=FIRST_CASE + i) for i in (0, 36, 72, 120)])
        data = dict(benchmark_revision=REVISION, archive_sha256=ARCHIVE, series=[series])
        with tempfile.TemporaryDirectory() as tmp, patch("prepare_tier5.extract") as download:
            folder = Path(tmp)
            download.return_value = folder / "gfx942"
            prepare(series, data, folder, folder/"env", folder/"outputs")
            self.assertEqual((folder/"env").read_text(), f"TIER5_BUNDLE={folder}/gfx942\n")
            self.assertEqual((folder/"outputs").read_text(), f"revision={REVISION}\nids=0 36 72 120\n")
            self.assertEqual(download.call_args.args[2:], ("tier5-10.2-gfx942.tar.gz", ARCHIVE))
