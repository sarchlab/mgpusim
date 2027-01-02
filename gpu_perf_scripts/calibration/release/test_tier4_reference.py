"""Check the complete Tier 4 release selection and dispatch pairing."""

from hashlib import sha256
import gzip
import json
from pathlib import Path
import tempfile
import unittest

from build_tier4_reference import AXIS, FIRST_CASE, MANIFEST, build_series, configurations
from build_wave_reference import largest
from workflow import REFERENCES, case_points, matrix_batches, matrix_jobs, read_reference, reference_paths, series_ids


class Tier4Test(unittest.TestCase):
    def test_release(self):
        source = Path(__file__).with_name("mi300x-tier4.json.gz")
        self.assertIn(source, reference_paths("v1.2"))
        with gzip.open(source) as f:
            reference = json.load(f)
        self.assertEqual(reference["manifest_sha256"], sha256(gzip.decompress(MANIFEST.read_bytes())).hexdigest())
        cases = configurations()
        self.assertEqual(len(cases), 2692)
        all_rows = read_reference(REFERENCES)
        jobs = [job for batch in matrix_batches(matrix_jobs(all_rows, None))
                for job in batch["jobs"] if job["sample"] == "tier4"]
        self.assertEqual(len(jobs), 216)
        selected = []
        for job in jobs:
            i, = series_ids(job["series"])
            row = all_rows["series"][i]
            self.assertEqual(row["kind"], "dsl")
            self.assertTrue(row["dedicated_job"])
            symbols = {name: symbol for symbol, name in row["kernel_symbols"].items()}
            for c in row["cases"]:
                idx = c["case"] - FIRST_CASE
                selected.append(idx)
                entry = cases[idx]
                self.assertEqual(c["revision"], reference["benchmark_revision"])
                self.assertEqual(row["benchmark"], "dsl_" + entry["op"])
                self.assertEqual(row["axis"], AXIS[entry["op"]])
                self.assertEqual(row["parameters"], dict(dsl=entry["dsl"], **entry["params"]))
                self.assertEqual((c["x"], c["repetitions"]), (entry["size"], 5))
                arg, digest = c["args"]
                self.assertEqual(arg, f"-case={idx}")
                self.assertRegex(digest, r"^-plan-sha256=[0-9a-f]{64}$")
                sim = [[symbols[k.split("(", 1)[0]], *dims, 120] for k, *dims, duration in c["launches"]]
                points = case_points(row, c, dict(status="complete", timer="wave-clock-v1", launches=sim))
                for point, launch in zip(points, c["launches"], strict=True):
                    self.assertEqual(point["group"], "full")
                    self.assertGreater(launch[-1], 0)
                    self.assertEqual(point["values"], {"mi300x": launch[-1], "mgpusim": 120})
        expected = [idx for idx, c in enumerate(cases) if c["size"] <= largest(
            {"benchmark": "dsl_" + c["op"], "parameters": dict(dsl=c["dsl"], **c["params"])})]
        self.assertEqual(len(expected), 2638)
        self.assertCountEqual(selected, expected)
        self.assertEqual(sum(len(c["launches"]) for row in reference["series"] for c in row["cases"]), 3220)

    def test_trace_must_match_pin(self):
        c = configurations()[0]
        revision = "a" * 40
        launch = dict(kernel="vec", trace="vec", grid=[512, 1, 1], workgroup=[128, 1, 1])
        rows = [dict(id=0, size=c["size"], repetition=i, launch=1, start_ns=10, end_ns=10+i,
                     kernel="vec()", grid=launch["grid"], workgroup=launch["workgroup"]) for i in range(1, 8)]
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "catalog").mkdir()
            raw = json.dumps(dict(**c, revision=revision, launches=[launch])).encode()
            (root / "catalog/0.json").write_bytes(raw)
            group, = build_series([c], rows, root, revision)
            result, = group["cases"]
            self.assertEqual(result["launches"][0][-1], 4)
            self.assertEqual(result["args"][1], f"-plan-sha256={sha256(raw).hexdigest()}")
            with self.assertRaises(ValueError):
                build_series([c], rows, root, "b" * 40)
            for bad in (rows[:-1], rows + rows[:1], [dict(r, grid=[256, 1, 1]) for r in rows],
                        [dict(r, kernel="other") for r in rows]):
                with self.assertRaises(ValueError):
                    build_series([c], bad, root, revision)
