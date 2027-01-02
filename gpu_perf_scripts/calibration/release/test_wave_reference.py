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

from build_wave_reference import LARGEST, SWEEPS, shrink
import empty_streams
import pool_plan
import pool_worker
import slaim_batch
import wave_reference
import workflow


class WaveReferenceTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.series = workflow.pool_reference("mgpusim-mi300x-test")["series"]
        cls.cases = {(s["benchmark"], c["case"]): (s, c) for s in cls.series for c in s["cases"]}

    def test_identity_and_shapes(self):
        self.assertEqual(len(self.cases), 45165)
        self.assertEqual(len(self.series), 9606)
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
            elif bench in ("store_ack_latency", "instruction_fetch_layout"):
                self.assertEqual(c["wave_clock"]["inline"], bench)
            else:
                self.assertEqual(list(c["wave_clock"]), ["manifest"])
            images.update(e["object_sha256"] for e in entries)
            self.assertTrue(all(r[1:-1] == e["grid"] + e["workgroup"] and empty_streams.valid_ns(r[-1])
                                for r, e in zip(hardware, entries[prefix:], strict=True)))
        self.assertEqual(streams, {2: 1768, 4: 1768})
        self.assertEqual(sum(prefixes.values()), 363)
        self.assertEqual(len(images), 1850)
        supplemental = {e["object_sha256"] for (b, _), (_, case) in self.cases.items()
                        if b in ("store_ack_latency", "instruction_fetch_layout")
                        for e in wave_reference.manifest(case["wave_clock"])}
        self.assertEqual(len(supplemental), 15)
        with ZipFile(wave_reference.IMAGES) as archive:
            self.assertEqual({p[:-6] for p in archive.namelist() if p.endswith(".delta")},
                             images - supplemental - {e["sha256"] for e in self.empty_images()})
            index = json.loads(archive.read("sources.json"))
            self.assertEqual(len(index), 442)
            self.assertEqual(sum("offsets" in v for v in index.values()), 58)

    @staticmethod
    def empty_images():
        with gzip.open(Path(__file__).with_name("mi300x-empty-streams.json.gz")) as f:
            return json.load(f)["images"].values()

    def test_shortened_sweeps_keep_every_selected_point(self):
        for benchmark, series, varied in (("mixbench", 20, ("flops_per_byte", "threads_per_block")),
                                          ("parboil_cutcp", 8, ("lattice_dim", "cutoff_radius"))):
            rows = [row for row in self.series if row["benchmark"] == benchmark]
            self.assertEqual(len({tuple(row["parameters"][name] for name in varied) for row in rows}), series)
            for row in rows:
                self.assertEqual(tuple(case["x"] for case in row["cases"]), SWEEPS[benchmark]["x"])
            self.assertEqual(list(shrink(rows)), rows)
        other = {"benchmark": "altis_bfs", "parameters": {}, "cases": [{"x": 3}]}
        long = {"benchmark": "parboil_cutcp", "parameters": {"cutoff_radius": 16}, "cases": [{"x": 5000}]}
        self.assertEqual(list(shrink([other, long])), [other])

    def test_largest_sizes_use_the_first_matching_limit(self):
        self.assertEqual(list(shrink(row for row in self.series if row["benchmark"] in LARGEST)),
                         [row for row in self.series if row["benchmark"] in LARGEST])
        lbm = {row["parameters"]["num_timesteps"]: max(case["x"] for case in row["cases"])
               for row in self.series if row["benchmark"] == "parboil_lbm"}
        self.assertEqual(lbm, {10: 224, 100: 72, 500: 32})
        # A benchmark can limit only some of its series.
        rows = [{"benchmark": "shoc_stencil2d", "parameters": {"iterations": n}, "cases": [{"x": 2048}, {"x": 8192}]}
                for n in (5, 50)]
        self.assertEqual(list(shrink(rows)), [rows[0], dict(rows[1], cases=[{"x": 2048}])])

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

    def test_pair_every_launch_and_reject_malformed_envelopes(self):
        definitions = workflow.benchmark_definitions(self.series)
        rejected = set()
        total = 0
        for i, series in enumerate(self.series):
            bench = series["benchmark"]
            for j, case in enumerate(series["cases"]):
                task = SimpleNamespace(series=i, index=j)
                entries = wave_reference.manifest(case["wave_clock"])
                trace = [[e["kernel_symbol"], *e["grid"], *e["workgroup"], n*10]
                         for n, e in enumerate(entries, 1)]
                good = dict(status="complete", launches=trace, timer=empty_streams.ABI)
                _, points, state, _ = pool_worker.paired_record(
                    task, series, definitions[bench], good, "complete", 0)
                self.assertEqual(state, "complete", (bench, case["case"]))
                count = len(case["launches"])
                self.assertEqual(len(points), count)
                self.assertTrue(all(p["values"] == {"mi300x": hw[-1], "mgpusim": sim[-1]}
                                    for p, hw, sim in zip(points, case["launches"], trace[-count:], strict=True)))
                total += count
                if bench not in rejected:
                    for bad in (dict(good, timer="dispatch"), dict(good, launches=trace[:-1]),
                                dict(good, launches=trace+trace[:1])):
                        _, points, state, _ = pool_worker.paired_record(
                            task, series, definitions[bench], bad, "complete", 0)
                        self.assertNotEqual(state, "complete")
                        self.assertTrue(all(p["values"]["mgpusim"] is None for p in points))
                    rejected.add(bench)
        self.assertEqual((len(rejected), total), (104, 684364))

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

    def test_measured_embedded_sources_retain_their_entry_names(self):
        with ZipFile(wave_reference.IMAGES) as archive:
            sources = json.loads(archive.read("sources.json"))
            measured = {key: set() for key, info in sources.items() if "offsets" in info and "path" in info}
            self.assertEqual(len(measured), 44)
            with gzip.open(wave_reference.MANIFESTS) as f:
                for entry in json.load(f)["symbols"]:
                    if entry["source_sha256"] in measured:
                        measured[entry["source_sha256"]].add(entry["kernel_symbol"])
            for sha, symbols in measured.items():
                info = sources[sha]
                base = wave_reference.original_path(info, {}).read_bytes()
                self.assertEqual(sha256(base).hexdigest(), info["sha256"])
                raw = wave_reference.reconstruct(base, info["offsets"], archive.read(sha+".source"), sha)
                self.assertTrue(symbols)
                for name in symbols:
                    self.assertTrue(name.encode()+b"\0" in raw, name)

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
