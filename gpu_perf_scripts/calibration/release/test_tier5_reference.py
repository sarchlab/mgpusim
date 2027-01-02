"""Check the complete measured inference grid and isolated collection validation."""

from argparse import Namespace
from collections import Counter
import gzip
from hashlib import sha256
from itertools import product
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from build_tier5_reference import FIRST_CASE, MANIFEST, build_series, configurations
from prepare_tier5 import prepare, same_replay
from workflow import BUDGET_SECONDS, REFERENCES, case_points, plan, read_reference, reference_paths, series_ids

REVISION = "f" * 40
ARCHIVE = "a" * 64
INITIAL_REVISION = "550f12e998e6d769c8e2c7a0fa78d0dd81c5bade"
WEIGHTS_REVISION = "34ab3684bc44d91055f6fd7ac02df4c31b8bbb5f"
LT_REVISION = "7ce9904e44fc602959edf0b348e8399c72e8eb9b"
# Each model's dispatch count and sum of MI300X medians in ns across all cases.
MEASURED = {
    260000: (19044, 121510980), 15000000: (16016, 134022568),
    42000000: (30948, 483893059), 110000000: (45748, 1047498851),
    135000000: (143792, 2343507326), 360000000: (153264, 3942551766),
}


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
    def test_v12_measurements(self):
        rows = read_reference([Path(__file__).with_name("mi300x-tier5.json.gz")])["series"]
        counts, totals = Counter(), Counter()
        for row in rows:
            for case in row["cases"]:
                counts[case["x"]] += len(case["launches"])
                totals[case["x"]] += sum(launch[-1] for launch in case["launches"])
        self.assertEqual({m: (counts[m], totals[m]) for m in counts}, MEASURED)

    def test_default_release_covers_every_case_once(self):
        source = Path(__file__).with_name("mi300x-tier5.json.gz")
        self.assertIn(source, reference_paths("v1.2"))
        with gzip.open(source) as f:
            baseline = json.load(f)
        self.assertEqual(baseline["weights_revision"], WEIGHTS_REVISION)
        self.assertEqual(baseline["archive_sha256"], "5a4b8a9a36972178df3d95381ff95cd60aa783f1a96f92dec50ca00198b4c579")
        self.assertEqual([c["plan_revision"] for c in baseline["collections"]],
                         [INITIAL_REVISION, WEIGHTS_REVISION, WEIGHTS_REVISION, LT_REVISION])
        manifest = gzip.decompress(MANIFEST.read_bytes())
        self.assertEqual(baseline["manifest_sha256"], sha256(manifest).hexdigest())
        reference = read_reference(REFERENCES)
        args = Namespace(benchmark=None, run_id="1", tag="", version="test", revision="test")
        with patch("report_db.dsn"), patch("report_db.open_run") as start, patch("builtins.print") as log:
            plan(reference, args)
        output = dict(call.args[0].split("=", 1) for call in log.call_args_list)
        self.assertLess(len(output["batches"].encode("utf-16-le")), 1024**2)
        names = {"tinystories_inference", "smollm2_inference"}
        jobs = [job for batch in json.loads(output["batches"]) for job in batch["jobs"] if job["sample"] in names]
        self.assertEqual(len(jobs), 95)
        self.assertEqual(BUDGET_SECONDS, 19800)
        specs = configurations()
        selected = []
        counts, totals, revisions = Counter(), Counter(), Counter()
        for job in jobs:
            i, = series_ids(job["series"])
            row = reference["series"][i]
            self.assertTrue(any(same_replay(row, pinned) for pinned in baseline["series"]))
            self.assertTrue(row["dedicated_job"])
            self.assertEqual(row["kind"], "full")
            self.assertEqual(start.call_args.args[2][job["sample"]]["scaling_param"], "model_size")
            for case in row["cases"]:
                idx = case["case"] - FIRST_CASE
                selected.append(idx)
                self.check_measurement(specs[idx], job, row, case)
                counts[case["x"]] += len(case["launches"])
                totals[case["x"]] += sum(launch[-1] for launch in case["launches"])
                revisions[case["plan_revision"]] += 1
        # Three FP8 cases with the largest batch and context take over a week each.
        dropped = [c for c in specs if c["id"] not in selected]
        self.assertEqual([(c["benchmark"], c["model_size"]) for c in dropped], [
            ("tinystories_inference", 110000000), ("smollm2_inference", 135000000), ("smollm2_inference", 360000000)])
        for c in dropped:
            self.assertEqual((c["precision"], c["batch"], c["context"]), ("fp8", 64, 1024))
        self.assertEqual(len(selected), len(set(selected)))
        self.assertEqual({m: (counts[m], totals[m]) for m in counts}, {
            260000: (19044, 86142590), 15000000: (16016, 107681730),
            42000000: (30948, 436848280), 110000000: (45562, 762077160),
            135000000: (140151, 1768970680), 360000000: (149383, 2912335880),
        })
        self.assertEqual(revisions, {INITIAL_REVISION: 5, WEIGHTS_REVISION: 105, LT_REVISION: 151})

    def check_measurement(self, spec, job, row, case):
        size = spec["model_size"]
        self.assertEqual(row["benchmark"], spec["benchmark"])
        self.assertEqual(job["sample"], spec["benchmark"])
        self.assertEqual(row["parameters"], {k: spec[k] for k in ("precision", "batch", "context")})
        self.assertEqual((case["x"], case["repetitions"], case["generated"]), (size, 5, spec["generated"]))
        self.assertEqual(case["args"][:4], [f"-model-size={size}", f"-precision={spec['precision']}",
                                             f"-batch={spec['batch']}", f"-context={spec['context']}"])
        self.assertRegex(case["args"][4], r"^-plan-sha256=[a-f0-9]{64}$")
        self.assertRegex(case["args"][5], r"^-expected-sha256=[a-f0-9]{64}$")
        self.assertEqual(case["args"][6:], ["-flush-kernel-dispatches"])
        launches = case["launches"]
        self.assertTrue(launches)
        symbols = {trace: name for name, trace in row["kernel_symbols"].items()}
        sim = [[symbols[trace], *dims, 300] for trace, *dims, _ in launches]
        points = case_points(row, case, dict(status="complete", timer="wave-clock-v1", launches=sim))
        self.assertEqual(len(points), len(launches))
        for point, launch in zip(points, launches):
            self.assertEqual(point["group"], "full")
            self.assertGreater(launch[-1], 0)
            self.assertEqual(point["values"], {"mi300x": launch[-1], "mgpusim": 300})
            self.assertNotIn("statuses", point)
        self.assertEqual(len({(p["launch"]["kernel"], p["launch"]["index"]) for p in points}), len(points))

    def test_full_manifest_job_expansion(self):
        cases = configurations()
        limits = {260000: 512, 15000000: 256, 42000000: 1024, 110000000: 1024,
                  135000000: 8192, 360000000: 8192}
        expected = {(m, p, b, c) for m, p, b, c in
                    product(limits, ("fp16", "bf16", "fp8"), (1, 4, 16, 64), (16, 64, 256, 1024))
                    if c <= limits[m]}
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            series = build_series(cases, [(REVISION, fixture(folder, cases))], folder)
        self.assertEqual(len(series), 96)
        seen = []
        for row in series:
            self.assertEqual((row["kind"], row["axis"]), ("full", "model_size"))
            p, b, context = [row["parameters"][k] for k in ("precision", "batch", "context")]
            for c in row["cases"]:
                m = c["x"]
                name = "tinystories_inference" if m <= 110000000 else "smollm2_inference"
                self.assertEqual(row["benchmark"], name)
                seen.append((m, p, b, context))
                self.assertEqual(c["generated"], min(8, limits[m] - context + 1))
        self.assertCountEqual(seen, expected)

    def test_profiler_timestamps_do_not_reorder_dispatches(self):
        cases = configurations()[:1]
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            rows = list(fixture(folder, cases))
            for row in rows:
                if row["launch"] == 2:
                    row.update(start_ns=50, end_ns=62)
            series, = build_series(cases, [(REVISION, rows)], folder)
            self.assertEqual([l[-1] for l in series["cases"][0]["launches"]], [4, 12])
            with self.assertRaises(ValueError):
                build_series(cases, [(REVISION, [rows[1], rows[0], *rows[2:]])], folder)
            rows[1]["end_ns"] = rows[1]["start_ns"]
            with self.assertRaises(ValueError):
                build_series(cases, [(REVISION, rows)], folder)

    def test_reject_wrong_collection(self):
        cases = configurations()[:1]
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            rows = list(fixture(folder, cases))
            for bad in (rows[:-1], rows + rows[:1], [dict(r, grid=[1,1,1]) for r in rows],
                        [dict(r, kernel="unexpected") for r in rows], [dict(r, warmer_gap_ns=-1) for r in rows]):
                with self.assertRaises(ValueError):
                    build_series(cases, [(REVISION, bad)], folder)
            with self.assertRaises(ValueError):
                build_series(cases, [("b"*40, rows)], folder)
            (folder / "expected/0.json").write_text('{"tokens": [], "maxima": []}')
            with self.assertRaises(ValueError):
                build_series(cases, [(REVISION, rows)], folder)

    def test_sparse_collection_keeps_original_ids_and_requires_exact_coverage(self):
        for bad in ([], [0, 0], [-1], [264]):
            with self.assertRaises(ValueError):
                configurations(bad)
        cases = configurations([168, 3])
        self.assertEqual([c["id"] for c in cases], [3, 168])
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            rows = list(fixture(folder, cases))
            first, second = [(REVISION, [r for r in rows if r["id"] == idx]) for idx in (3, 168)]
            series = build_series(cases, [second, first], folder)
            self.assertEqual([s["cases"][0]["case"] - FIRST_CASE for s in series], [3, 168])
            for groups in ([first], [first, first], [second, ("a"*40, first[1])]):
                with self.assertRaises(ValueError):
                    build_series(cases, groups, folder)
            with self.assertRaises(ValueError):
                build_series(cases[:1], [first, second], folder)
            with self.assertRaises(ValueError):
                build_series(configurations(), [first, second], folder)

    def test_prepare_one_series(self):
        launch = ["kernel", 128, 1, 1, 64, 1, 1, 100]
        cases = [dict(case=FIRST_CASE + i, args=[str(i)], launches=[launch], clock_warmup="vector_add")
                 for i in (0, 36, 72, 120)]
        series = dict(cases=cases)
        data = dict(weights_revision=REVISION, archive_sha256=ARCHIVE, series=[series])
        with tempfile.TemporaryDirectory() as tmp, patch("prepare_tier5.extract") as download:
            folder = Path(tmp)
            download.return_value = folder / "gfx942"
            for changed in (list(reversed(cases)), cases[:1]*2,
                            [dict(cases[0], args=["other"]), *cases[1:]],
                            [dict(cases[0], launches=[["other", *launch[1:]]]), *cases[1:]]):
                with self.assertRaises(ValueError):
                    prepare(dict(cases=changed), data, folder, folder/"env", folder/"outputs")
            download.assert_not_called()
            measured = [dict(case=c["case"], args=c["args"], launches=[[*launch[:-1], 120]],
                             vector_add_warmup=False) for c in cases]
            prepare(dict(cases=measured), data, folder, folder/"env", folder/"outputs")
            self.assertEqual((folder/"env").read_text(), f"TIER5_BUNDLE={folder}/gfx942\n")
            self.assertEqual((folder/"outputs").read_text(), f"revision={REVISION}\nids=0 36 72 120\n")
            self.assertTrue(download.call_args.args[1].endswith("/tier5-kernels-v2"))
            # The release can leave out the largest sizes.
            prepare(dict(cases=measured[:-1]), data, folder, folder/"env", folder/"fewer")
            self.assertEqual((folder/"fewer").read_text(), f"revision={REVISION}\nids=0 36 72\n")
            self.assertEqual(download.call_args.args[2:], ("tier5-10.2-gfx942.tar.gz", ARCHIVE))
