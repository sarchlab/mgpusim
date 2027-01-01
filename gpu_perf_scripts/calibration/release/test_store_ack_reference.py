"""Store Ack Latency import, scheduling, replay and report checks."""

import gzip
import json
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import build_store_ack_reference as capture
import pool_plan
import slaim_batch
import workflow
from test_empty_streams import write_trace


class StoreAckTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        with gzip.open(Path(__file__).with_name("mi300x-store-ack.json.gz")) as source:
            cls.data = json.load(source)
        cls.series = cls.data["series"]

    def test_plan_and_physical_dispatches(self):
        self.assertEqual(len(self.series), 14)
        self.assertEqual(self.data["revision"], capture.REVISION)
        physical = self.data["physical_dispatches"]
        self.assertEqual(len(physical), 294)
        rows = list(pool_plan.tasks(dict(enumerate(self.series))))
        self.assertEqual(len(rows), 98)
        self.assertEqual(len({r[4] for r in rows}), 98)  # No pruning across burst sizes.
        definition = workflow.benchmark_definitions(self.series)[capture.BENCH]
        self.assertEqual(definition["scaling_param"], "burst")
        for group in self.series:
            self.assertEqual([case["x"] for case in group["cases"]], list(capture.BURSTS))
            for case in group["cases"]:
                start = 3 * (case["case"] - 1)
                a, measured, b = physical[start:start+3]
                name = f'store_ack_latency_k{case["x"]}'
                self.assertEqual([r["kernel_symbol"] for r in (a, measured, b)], [capture.COPY, name, capture.COPY])
                self.assertEqual([r["launch"] for r in (a, measured, b)], [1, 2, 3])
                self.assertEqual(measured["grid"], [64*group["parameters"]["waves"], 1, 1])
                entry, = case["wave_clock"]["launches"]
                self.assertEqual(entry["source_sha256"], capture.digest(capture.SOURCES / (name+".hsaco")))
                self.assertTrue(all(measured[k] == v for k, v in entry.items()))
                self.assertEqual(case["launches"], [[capture.BENCH, *entry["grid"], *entry["workgroup"],
                                                    measured["duration_ns"]]])

    def test_capture_clock_policy(self):
        def record(event):
            limits = (500, 2100) if event in ("before", "restored") else (1680, 1680)
            domains = {f"GFX_{i}": dict(MIN_CLK=limits[0], MAX_CLK=limits[1]) for i in range(8)}
            return dict(event=event, gpu="AMD Instinct MI300X VF", requested_mhz=1680, pci="0", domains=domains)

        rows = [record(e) for e in ("before", "applied", "sample", "before_restore", "restored")]
        with TemporaryDirectory() as tmp:
            path = Path(tmp)/"clocks.jsonl"

            def check(events):
                path.write_text("".join(json.dumps(r) + "\n" for r in events))
                capture.validate_clock(path)

            check(rows)
            with self.assertRaisesRegex(ValueError, "Missing capture clock checks"):
                check(rows[:-1])
            with self.assertRaisesRegex(ValueError, "Unexpected GPU or clock policy"):
                check([*rows[:2], dict(rows[2], requested_mhz=1600), *rows[3:]])
            for index in (2, 4):
                with patch.dict(rows[index]["domains"]["GFX_7"], MAX_CLK=1700):
                    with self.assertRaisesRegex(ValueError, "Unexpected clock bounds"):
                        check(rows)

    def test_capture_rejects_wrong_dispatch_and_result(self):
        ledger = self.data["physical_dispatches"][:3]
        rows = []
        for entry in ledger:
            raw = dict(Dispatch_Id=entry["launch"], Kernel_Symbol=entry["kernel_symbol"],
                       Kernel_Name=entry["kernel"], GPU_Arch=entry["gpu_arch"], Agent_Id=1, Queue_Id=2,
                       Group_Segment_Size=entry["group_segment_size"], Private_Segment_Size=0,
                       Kernarg_Storage="gpu-coarse", Wave_Log_Storage="gpu-coarse", Duration_ns=entry["duration_ns"])
            for field in ("Grid", "Workgroup"):
                raw.update({f"{field}_Size_{axis}": width
                            for axis, width in zip("XYZ", entry[field.lower()], strict=True)})
            rows.append(raw)
        run = dict(case=1, rep=1, status="ok", trace_dir="dispatch/store_ack_latency/1/1",
                   traces=["clock_kernel_trace.csv"])
        params = dict(self.series[0]["parameters"], burst=1)
        event = dict(type="kernel", name="store_ack_latency_k1", iter=0,
                     params=dict(params, threads_per_block=64, payload_bytes_moved=32*2**20,
                                 verification="full_cpu_v1"))

        def read():
            return capture.read_process(Path("."), run, event["name"], params)

        with patch.object(capture, "lines", return_value=[event]), patch.object(capture, "csv_rows") as trace:
            trace.return_value = rows
            self.assertEqual(read(), rows)
            for bad in (rows[1:], rows[::-1], [*rows, rows[0]],
                        [rows[0], dict(rows[1], Grid_Size_X=128), rows[2]]):
                trace.return_value = bad
                with self.assertRaises(ValueError):
                    read()
            trace.return_value = rows
            event["params"]["verification"] = "none"
            with self.assertRaises(ValueError):
                read()

    def test_both_workers_and_symbol_pairing(self):
        series = self.series[-1]
        case = series["cases"][-1]
        task = SimpleNamespace(series=len(self.series)-1, index=6, seconds_left=60)
        packed = json.loads(json.dumps(slaim_batch.config(self.series, task)))
        entry, = case["wave_clock"]["launches"]

        def simulate(cmd, *, cwd, **kwargs):
            self.assertIn("-calibration-mode", cmd)
            self.assertIn("-verify", cmd)
            manifest = json.loads((cwd / "replay.json").read_text())
            self.assertEqual(manifest["launches"], [entry])
            elf = cwd / (entry["object_sha256"] + ".hsaco")
            self.assertEqual(sha256(elf.read_bytes()).hexdigest(), entry["object_sha256"])
            write_trace(cwd, [entry])
            return process

        with TemporaryDirectory() as tmp, patch("workflow.subprocess.Popen") as run:
            process = run.return_value
            process.__enter__.return_value.returncode = 0
            run.side_effect = simulate
            for i, payload in enumerate((case, packed)):
                result = workflow.run_case(capture.BENCH, payload, Path(tmp)/str(i), 60)
                point, = workflow.case_points(series, case, result)
                self.assertEqual(point["values"]["mgpusim"], 50)
                self.assertEqual(point["launch"]["kernel"], capture.BENCH)
                result["launches"][0][0] = "store_ack_latency_k32"
                bad, = workflow.case_points(series, case, result)
                self.assertIsNone(bad["values"]["mgpusim"])
            run.reset_mock()
            for i, invalid in enumerate([dict(packed, args=["-stream-index=4"]),
                                         dict(packed, wave_clock=dict(case["wave_clock"], inline="unknown"))]):
                failed = workflow.run_case(capture.BENCH, invalid, Path(tmp)/f"bad{i}", 60)
                self.assertEqual(failed["status"], "failed")
            run.assert_not_called()
