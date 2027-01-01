"""Check both launch positions, including the zero-shift configuration."""

import gzip
import json
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import build_instruction_fetch_layout_reference as capture
import pool_plan
import slaim_batch
import workflow
from test_empty_streams import write_trace


class LayoutTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        path = Path(__file__).with_name("mi300x-instruction-fetch-layout.json.gz")
        with gzip.open(path) as source:
            cls.data = json.load(source)
        cls.series = cls.data["series"]

    def test_plan_and_image_binding(self):
        self.assertEqual(self.data["revision"], capture.REVISION)
        self.assertEqual([s["parameters"]["workgroups"] for s in self.series], [1, 16])
        tasks = list(pool_plan.tasks(dict(enumerate(self.series))))
        self.assertEqual(len(tasks), 16)
        self.assertEqual(len({r[4] for r in tasks}), 16)
        definition = workflow.benchmark_definitions(self.series)[capture.BENCH]
        self.assertEqual(definition["scaling_param"], "shift_bytes")
        self.assertEqual(definition["params"]["shift_bytes"]["unit"], "B")
        source = capture.digest(capture.SOURCE)
        images = {}
        for series in self.series:
            count = series["parameters"]["workgroups"]
            self.assertEqual([case["x"] for case in series["cases"]], list(capture.SHIFTS))
            for case in series["cases"]:
                symbol = f'instruction_fetch_layout_{case["x"]}'
                first, second = case["wave_clock"]["launches"]
                self.assertEqual(first, second)
                self.assertEqual(first["kernel_symbol"], symbol)
                self.assertEqual(first["grid"], [256 * count, 1, 1])
                self.assertEqual(first["workgroup"], [256, 1, 1])
                self.assertEqual(first["source_sha256"], source)
                self.assertEqual(images.setdefault(symbol, first["object_sha256"]), first["object_sha256"])
                self.assertEqual(case["args"], [f'-shift-bytes={case["x"]}', f"-workgroups={count}",
                                               "-waves-per-group=4", "-launch-count=2"])
        self.assertEqual(len(set(images.values())), 8)

    def test_capture_requires_exact_pair(self):
        name = "instruction_fetch_layout_0"
        params = dict(workgroups=1, waves_per_group=4, launch_count=2, shift_bytes=0)
        event = dict(type="kernel", name=name, iter=0,
                     params=dict(params, vector_add_warmup=False, verification="setup_flags_v1"))
        run = dict(case=1, rep=1, trace_dir=f"dispatch/{capture.BENCH}/1/1", status="ok",
                   traces=["clock_kernel_trace.csv"])
        row = dict(Kernel_Symbol=name, Kernel_Name=name, Agent_Id=2, Queue_Id=1, GPU_Arch="gfx942",
                   Private_Segment_Size=0, Group_Segment_Size=0, Kernarg_Storage="gpu-coarse",
                   Wave_Log_Storage="gpu-coarse", Duration_ns=500, Grid_Size_X=256, Grid_Size_Y=1,
                   Grid_Size_Z=1, Workgroup_Size_X=256, Workgroup_Size_Y=1, Workgroup_Size_Z=1)
        first, second = dict(row, Dispatch_Id=1), dict(row, Dispatch_Id=2)
        with patch.object(capture, "lines", return_value=[event]), patch.object(capture, "csv_rows") as trace:
            def check(rows):
                trace.return_value = rows
                return capture.read_process(Path("."), run, name, params)

            self.assertEqual(check([first, second]), [first, second])
            bad = [[first], [second, first], [first, second, second]]
            for change in (dict(Queue_Id=2), dict(Kernel_Symbol="instruction_fetch_layout_64"),
                           dict(Grid_Size_X=4096), dict(Wave_Log_Storage="host"), dict(Duration_ns=51)):
                bad.append([first, dict(second, **change)])
            for rows in bad:
                with self.assertRaises(ValueError):
                    check(rows)
            event["params"]["verification"] = "skipped"
            with self.assertRaises(ValueError):
                check([first, second])

    def test_worker_replay_and_positional_pairing(self):
        series, task = self.series[0], SimpleNamespace(series=0, index=0, seconds_left=60)
        case = series["cases"][0]
        packed = json.loads(json.dumps(slaim_batch.config(self.series, task)))
        dispatches = case["wave_clock"]["launches"]

        def simulate(cmd, *, cwd, **kwargs):
            for flag in ("-calibration-mode", "-verify", "-timing", "-shift-bytes=0"):
                self.assertIn(flag, cmd)
            self.assertEqual(json.loads((cwd/"replay.json").read_text())["launches"], dispatches)
            digest = dispatches[0]["object_sha256"]
            self.assertEqual(sha256((cwd / f"{digest}.hsaco").read_bytes()).hexdigest(), digest)
            write_trace(cwd, dispatches)
            return process

        with TemporaryDirectory() as tmp, patch("workflow.subprocess.Popen") as run:
            process = run.return_value
            process.__enter__.return_value.returncode = 0
            run.side_effect = simulate
            for i, payload in enumerate((case, packed)):
                result = workflow.run_case(capture.BENCH, payload, Path(tmp)/str(i), 60)
                points = workflow.case_points(series, case, result)
                self.assertEqual([p["launch"] for p in points],
                                 [dict(kernel=capture.BENCH, index=j) for j in (1, 2)])
                self.assertEqual([p["values"]["mgpusim"] for p in points], [50, 100])
                self.assertEqual([p["values"]["mi300x"] for p in points], [r[-1] for r in case["launches"]])
                result["launches"][1][0] = "instruction_fetch_layout_64"
                rejected = workflow.case_points(series, case, result)
                self.assertEqual([p["values"]["mgpusim"] for p in rejected], [None, None])
