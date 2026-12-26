"""Fixed HIP stream selection through capture, planning, execution and reporting."""

import base64
import csv
import gzip
import hashlib
import json
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import build_empty_streams_reference as capture
import empty_streams as streams
import pool_plan
import slaim_batch
import workflow


def write(path, payload):
    path.write_bytes(gzip.compress(json.dumps(payload).encode()))


def reference(configs, *, pilot=True):
    images = {}
    for symbol in streams.NAMES:
        data = symbol.encode()
        sha = hashlib.sha256(data).hexdigest()
        files = {sha + ".hsaco": base64.b64encode(gzip.compress(data)).decode()}
        images[symbol] = dict(sha256=sha, source_sha256="a"*64, files=files)
    rows = [dict(config=c._asdict(), duration_ns=[10*(n+1) for n in range(len(c.sequence()))]) for c in configs]
    return dict(format=streams.FORMAT, pilot=pilot, gpu="MI300X", images=images,
                repetitions=5, vector_add_warmup=False, measurements=rows)


class EmptyStreamsTest(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.configs = [streams.Config(64, 128, q, "end", 3, "ABA", "system") for q in (2, 4)]

    def test_full_future_release_and_preview(self):
        legacy = self.root / "old.gz"
        write(legacy, dict(series=[dict(benchmark="empty_kernel", parameters=dict(release_fence="agent")),
                                   dict(benchmark="keep", sample="keep", kind="full", parameters={}, axis="n",
                                        cases=[dict(case=9, x=1, args=[], launches=[])])]))
        supplement = self.root / "new.gz"
        write(supplement, reference(streams.catalog(), pilot=False))
        self.assertNotIn(supplement, workflow.REFERENCES)
        with patch.object(workflow, "REFERENCES", [legacy, supplement]):
            for key in ("mgpusim-mi300x-vNext", "mgpusim-mi300x-preview-9"):
                ref = workflow.pool_reference(key)
                self.assertEqual(ref["series"][0]["sample"], "keep")
                selected = pool_plan.select(ref, "empty_kernel")
                tasks = list(pool_plan.tasks(selected))
                self.assertEqual((len(tasks), workflow.point_count(selected.values())), (4182, 11798))
                self.assertEqual(len({t[3] for t in tasks}), 4182)
                self.assertEqual(len({case["case"] for s in selected.values() for case in s["cases"]}), 4182)
                workflow.matrix_batches(workflow.matrix_jobs(ref, "empty_kernel"))
                definition = workflow.benchmark_definitions(selected.values())["empty_kernel"]
                self.assertEqual(definition["scaling_param"], "num_blocks")
                self.assertIn("stream_index", definition["params"])
                self.assertNotIn("release_fence", definition["params"])
                self.assertIn("wave-clock", definition["values"]["mi300x"]["name"])
                for row in selected.values():
                    self.assertIn(row["parameters"]["stream_index"], (2, 4))
                    for case in row["cases"]:
                        self.assertIn(f'-stream-index={row["parameters"]["stream_index"]}', case["args"])
                        self.assertEqual(case["repetitions"], 5)

    def test_incomplete_capture_is_never_the_default(self):
        path = self.root / "ref.gz"
        write(path, reference(self.configs))
        with self.assertRaises(ValueError):
            workflow.read_reference([path])
        self.assertEqual(len(workflow.read_reference([path], allow_pilot=True)["series"]), 2)
        for payload in [reference(self.configs, pilot=False), reference(self.configs[:1]),
                        reference(self.configs*2), reference([self.configs[0]._replace(stream_index=1)])]:
            with self.assertRaises(ValueError):
                streams.series(payload, allow_pilot=True)

    def test_reduction_pairs_each_position_across_five_processes(self):
        (self.root / "single").mkdir()
        (self.root / "single/collection.json").write_text(json.dumps(dict(
            timer="wave-clock", repetitions=5, cpu_verification="on", benchmark_revision="c"*40)))
        samples = [(c, i, i) for c in self.configs for i in range(1, 6)]
        raw = [[10, 90, 30], [80, 50, 10], [20, 10, 50], [30, 70, 20], [40, 20, 70]]
        images = reference([])["images"]

        def read(rep, cfg, loaded, objects, source):
            loaded.update(images)
            return raw[rep-1]

        with patch.object(capture, "single_runs", return_value=[]), \
                patch.object(capture, "read_trace", side_effect=read), \
                patch.object(capture, "triple_runs") as runs:
            runs.side_effect = [[], samples]
            result = capture.build(self.root, self.root, pilot=True)
            for measurement in result["measurements"]:
                self.assertEqual(measurement["duration_ns"], [30, 50, 30])
            for broken in (samples[:-1], samples + samples[:1]):
                runs.side_effect = [[], broken]
                with self.assertRaises(ValueError):
                    capture.build(self.root, self.root, pilot=True)

    def test_hosted_and_prebuilt_workers_use_only_clock_records(self):
        rows = streams.series(reference(self.configs), allow_pilot=True)
        case = rows[1]["cases"][0]
        task = SimpleNamespace(series=1, index=0, seconds_left=3600)
        packed = json.loads(json.dumps(slaim_batch.config(rows, task)))

        def launch(command, *, cwd, **kwargs):
            self.assertIn("-mi300x-xcd-skew", command)
            self.assertIn("-stream-index=4", command)
            self.assertIn("-sync-mode=end", command)
            self.assertIn("-launch-sequence=ABA", command)
            self.assertIn("-fence-scope=system", command)
            manifest = json.loads(Path(command[-1].split("=", 1)[1]).read_text())
            self.assertEqual(manifest.pop("objects"), ".")
            for i, entry in enumerate(manifest["launches"], 1):
                image = cwd / (entry["object_sha256"] + ".hsaco")
                self.assertEqual(image.read_text(), entry["kernel_symbol"])
                entry.update(ordinal=i, duration_ns=50*i)
            (cwd / "wave-clock.json").write_text(json.dumps(manifest))
            return process

        with patch("workflow.simulated_launches", side_effect=AssertionError("CP fallback")), \
                patch("workflow.subprocess.Popen") as run:
            process = run.return_value
            process.__enter__.return_value.returncode = 0
            run.side_effect = launch
            for n, input_case in enumerate((case, packed)):
                result = workflow.run_case("empty_kernel", input_case, self.root / str(n), 60)
                points = workflow.case_points(rows[1], case, result)
                self.assertEqual([p["values"]["mgpusim"] for p in points], [50, 100, 150])
                self.assertEqual([p["values"]["mi300x"] for p in points], [10, 20, 30])
                self.assertEqual([p["launch"]["index"] for p in points], [1, 1, 2])
                self.assertEqual([p["non_scaling_params"]["stream_index"] for p in points], [4]*3)
            run.side_effect = None
            bad = workflow.run_case("empty_kernel", case, self.root / "invalid", 60)
            self.assertEqual(bad["status"], "verification_failed")
            del packed["wave_clock"]
            self.assertEqual(workflow.run_case("empty_kernel", packed, self.root / "legacy", 60)["status"], "failed")

    def test_reject_misordered_or_malformed_simulator_trace(self):
        case = streams.series(reference(self.configs), allow_pilot=True)[0]["cases"][0]
        clock = case["wave_clock"]
        original = [dict(entry, ordinal=i, duration_ns=50) for i, entry in enumerate(clock["launches"], 1)]
        for delta in (dict(ordinal=3), dict(kernel_symbol="wrong"), dict(object_sha256="0"*64),
                      dict(grid=[10, 1, 1]), dict(duration_ns=0), dict(duration_ns=25)):
            launches = [original[0], dict(original[1], **delta), original[2]]
            report = dict(abi=streams.ABI, arch=streams.ARCH, launches=launches)
            (self.root / "wave-clock.json").write_text(json.dumps(report))
            with self.subTest(delta=delta), self.assertRaises(ValueError):
                streams.results(clock, self.root)

    def test_hardware_queue_order_and_launch_identity(self):
        cfg = self.configs[1]
        (self.root / "queue_order.csv").write_text("".join(f"18,{i+10}\n" for i in range(1, 9)))
        images = reference([])["images"]
        data = []
        for i, launch in enumerate(streams.manifest(cfg, images), 1):
            symbol = launch["kernel_symbol"]
            row = dict(Dispatch_Id=i, Agent_Id=18, Queue_Id=14, Duration_ns=20*i, Kernel_Symbol=symbol,
                       Kernel_Name=streams.NAMES[symbol], GPU_Arch="gfx942", Source_SHA256="a"*64,
                       Object_SHA256=launch["object_sha256"], Private_Segment_Size=0, Group_Segment_Size=0,
                       Kernarg_Storage="gpu-coarse", Wave_Log_Storage="gpu-coarse")
            row.update(zip(capture.SIZES, launch["grid"] + launch["workgroup"]))
            data.append(row)

        def read(rows):
            path = self.root / "clock_kernel_trace.csv"
            with path.open("w") as file:
                writer = csv.DictWriter(file, fieldnames=data[0])
                writer.writeheader()
                writer.writerows(rows)
            return capture.read_trace(path, cfg, images, self.root, "a"*64)

        self.assertEqual(read(data), [20, 40, 60])
        for change in (dict(Queue_Id=4), dict(Duration_ns=0), dict(Dispatch_Id=2), dict(Source_SHA256="c"*64),
                       dict(Wave_Log_Storage="cpu-fine"), dict(Kernel_Symbol="empty_kernel_b"), dict(Grid_Size_X=64)):
            with self.subTest(change=change), self.assertRaises(ValueError):
                read([dict(data[0], **change), *data[1:]])
        with self.assertRaises(ValueError):
            read(data[:-1])
