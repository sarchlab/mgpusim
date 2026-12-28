"""End-to-end invariants for the release wave-clock baseline."""

from collections import Counter
from hashlib import sha256
import gzip
import json
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch
from zipfile import ZipFile

import empty_streams
import pool_plan
import slaim_batch
import wave_reference
import workflow


class WaveReferenceTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.series = workflow.pool_reference("mgpusim-mi300x-test")["series"]
        cls.cases = {(s["benchmark"], c["case"]): (s, c) for s in cls.series for c in s["cases"]}

    def test_identity_and_shapes(self):
        self.assertEqual(len(self.cases), 49069)
        self.assertEqual(len(self.series), 10555)
        prefixes, images, streams = Counter(), set(), Counter()
        for (bench, _), (s, c) in self.cases.items():
            self.assertEqual(c["repetitions"], 5)
            self.assertIs(c["vector_add_warmup"], False)
            entries = wave_reference.manifest(c["wave_clock"])
            hardware = c["launches"]
            prefix = len(entries)-len(hardware)
            self.assertEqual(prefix, 1 if bench.startswith("pointer_chasing_") else len(c.get("setup_launches", ())))
            prefixes[bench] += prefix
            if bench == "empty_kernel":
                streams[s["parameters"]["stream_index"]] += 1
            else:
                self.assertEqual(list(c["wave_clock"]), ["manifest"])
            images.update(e["object_sha256"] for e in entries)
            self.assertTrue(all(r[1:-1] == e["grid"] + e["workgroup"] and empty_streams.valid_ns(r[-1])
                                for r, e in zip(hardware, entries[prefix:], strict=True)))
        self.assertEqual(streams, {2: 2091, 4: 2091})
        self.assertEqual(sum(prefixes.values()), 363)
        self.assertEqual(len(images), 1835)
        with ZipFile(wave_reference.IMAGES) as archive:
            self.assertEqual({p[:-6] for p in archive.namelist() if p.endswith(".delta")},
                             images - {e["sha256"] for e in self.empty_images()})
            index = json.loads(archive.read("sources.json"))
            self.assertEqual(len(index), 442)
            self.assertEqual(sum("offsets" in v for v in index.values()), 58)

    @staticmethod
    def empty_images():
        with gzip.open(workflow.REFERENCES[-1]) as f:
            return json.load(f)["images"].values()

    def test_special_cases(self):
        copies = []
        placements = []
        for (name, _), (_, case) in self.cases.items():
            if "runtime_prefix" in case:
                before = case["runtime_prefix"]
                self.assertEqual((name, before["role"], before["kernel_symbol"], before["physical_launch"]),
                                 ("rocsparse", "runtime", "__amd_rocclr_copyBuffer", 1))
                self.assertIn("-operation=spgemm_numeric", case["args"])
                self.assertEqual(len(case["launches"]), 1)
                self.assertEqual(len(wave_reference.manifest(case["wave_clock"])), 1)
                copies.append(case["case"])
            if name == "l2_index_placement":
                self.assertEqual(len(case["measured_slots"]), 5)
                selected = case["measured_slots"][case["replay_rep"]-1]
                self.assertIn(f"-slot={selected}", case["args"])
                placements.append(selected)
        self.assertEqual(len(copies), 16)
        self.assertEqual(len(placements), 112)

    def test_chase_must_have_both_launches(self):
        series, case = self.cases["pointer_chasing_scalar", 130]
        entries = wave_reference.manifest(case["wave_clock"])
        trace = [[e["kernel_symbol"], *e["grid"], *e["workgroup"], 100*i]
                 for i, e in enumerate(entries, 1)]
        for rows, timer, expected in ((trace, empty_streams.ABI, 200), (trace[:1], empty_streams.ABI, None),
                                     (trace, "dispatch", None), ([*trace, trace[1]], empty_streams.ABI, None)):
            result = dict(status="complete", launches=rows, timer=timer)
            point, = workflow.case_points(series, case, result)
            self.assertEqual(point["values"]["mgpusim"], expected)

    def test_worker_reconstructs_measured_source_and_image(self):
        series, case = next(pair for pair in self.cases.values() if pair[0]["sample"] == "fir")
        task = SimpleNamespace(series=0, index=0, seconds_left=60)
        packed = slaim_batch.config([series], task)
        self.assertNotIn("launches", packed)
        self.assertLess(len(json.dumps(packed)), 1024)
        self.assertEqual(packed["wave_clock"], case["wave_clock"])
        with TemporaryDirectory() as path:
            root = Path(path)
            data, env = wave_reference.prepare(packed["wave_clock"], root, {})
            entry, = data["launches"]
            bindings = json.loads(Path(env["MGPUSIM_CLOCK_BINDINGS"]).read_text())
            pinned, = bindings
            self.assertNotEqual(pinned, entry["source_sha256"])
            self.assertEqual(bindings[pinned], entry["source_sha256"])
            for field, ext in (("source_sha256", ".co"), ("object_sha256", ".hsaco")):
                self.assertEqual(sha256((root/(entry[field]+ext)).read_bytes()).hexdigest(), entry[field])
            with patch("wave_reference.original_path", return_value=root/(entry["source_sha256"]+".co")):
                with self.assertRaisesRegex(ValueError, "Wrong pinned source"):
                    wave_reference.prepare(case["wave_clock"], root, {})
            wrong = dict(case, wave_clock={"manifest": -1})
            with patch("workflow.subprocess.Popen") as launch:
                failed = workflow.run_case("fir", wrong, root/"bad", 10)
                launch.assert_not_called()
                self.assertEqual(failed["status"], "failed")

    def test_identity_includes_timer_and_hardware_reference(self):
        series, case = self.cases["pointer_chasing_scalar", 130]
        def fingerprint(c):
            return next(pool_plan.tasks({0: dict(series, cases=[c])}))[3]
        original = fingerprint(case)
        self.assertNotEqual(original, fingerprint(dict(case, wave_clock={"manifest": 0})))
        self.assertNotEqual(original, fingerprint(dict(case, launches=[[*case["launches"][0][:-1], 42]])))
