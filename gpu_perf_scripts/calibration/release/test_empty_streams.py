"""Fixed HIP stream selection through capture, planning, execution and reporting."""

import base64
import csv
import gzip
import hashlib
from itertools import product
import json
import sqlite3
from contextlib import closing
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import build_empty_streams_reference as capture
import empty_streams as streams
import pool_plan
import slaim_artifacts
import slaim_batch
import slaim_worker
import workflow


def write(path, payload):
    path.write_bytes(gzip.compress(json.dumps(payload).encode()))


def write_csv(path, rows):
    with path.open("w", newline="") as file:
        writer = csv.DictWriter(file, fieldnames=rows[0])
        writer.writeheader()
        writer.writerows(rows)


def write_trace(directory, launches):
    with closing(sqlite3.connect(directory / "timing.sqlite3")) as db:
        db.execute('DROP TABLE IF EXISTS "mgpusim$kernel_wave_spans"')
        db.execute("""
            CREATE TABLE "mgpusim$kernel_wave_spans" (
              LaunchID, ABI, Arch, Kernel, SourceSHA256, ObjectSHA256, KernargStorage, WaveLogStorage,
              GridX, GridY, GridZ, GroupX, GroupY, GroupZ, PrivateSegmentSize, GroupSegmentSize,
              BeginTick, EndTick, DurationNS)
        """)
        # Dispatches can finish out of order.
        for i, entry in reversed(list(enumerate(launches, 1))):
            row = [i, streams.ABI, streams.ARCH, entry["kernel_symbol"], entry["source_sha256"],
                   entry["object_sha256"], entry["kernarg_storage"], entry["wave_log_storage"],
                   *entry["grid"], *entry["workgroup"], entry["private_segment_size"],
                   entry["group_segment_size"], 11, 11 + 5*i, 50*i]
            db.execute('INSERT INTO "mgpusim$kernel_wave_spans" VALUES (' + ','.join('?'*len(row)) + ')', row)
        db.commit()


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
                self.assertEqual((len(tasks), workflow.point_count(selected.values())), (3536, 10200))
                self.assertEqual(len({t[3] for t in tasks}), 3536)
                self.assertEqual(len({case["case"] for s in selected.values() for case in s["cases"]}), 3536)
                workflow.matrix_batches(workflow.matrix_jobs(ref, "empty_kernel"))
                definition = workflow.benchmark_definitions(selected.values())["empty_kernel"]
                self.assertEqual(definition["scaling_param"], "num_blocks")
                self.assertIn("stream_index", definition["params"])
                self.assertNotIn("release_fence", definition["params"])
                self.assertIn("wave-clock", definition["values"]["mi300x"]["name"])
                largest = {mode: max(case["x"] for row in selected.values() for case in row["cases"]
                                     if row["parameters"]["sync_mode"] == mode) for mode in ("each", "end")}
                self.assertEqual(largest, {"each": 32768, "end": 262144})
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

    def make_recordings(self):
        # One paired grid and five fresh recordings per collector.
        source = capture.digest(capture.SOURCE)
        symbol = "_Z12empty_kernelv"
        image = symbol.encode()
        sha = hashlib.sha256(image).hexdigest()
        (self.root / f"{sha}.hsaco").write_bytes(image)
        meta = dict(abi="wave-clock-v1", arch="gfx942", descriptor=3200, kernel=symbol, generator="f"*64,
                    source_sha256=source, sha256=sha, wave_log_storage="gpu-coarse", copy_size=0,
                    original_size=0, trailer_offset=0, kernarg_size=32, alignment=16)
        (self.root / f"{sha}.json").write_text(json.dumps(meta))
        index = self.root / f'{source}-3200-{meta["generator"]}.idx'
        index.write_text(f'{source} 3200 gfx942 {meta["generator"]} {sha} 0 0 0 32 16 {symbol}.kd')
        raw = [[10, 90, 30], [80, 50, 10], [20, 10, 50], [30, 70, 20], [40, 20, 70]]

        def trace(folder, q, durations):
            folder.mkdir(parents=True)
            order = folder / "queue_order.csv"
            order.write_text("".join(f"18,{i+10}\n" for i in range(1, 9)))
            path = folder / "clock_kernel_trace.csv"
            row = dict(Agent_Id=18, Queue_Id=q+10, Kernel_Symbol=symbol, Kernel_Name="empty_kernel()",
                       GPU_Arch="gfx942", Source_SHA256=source, Object_SHA256=sha, Private_Segment_Size=0,
                       Group_Segment_Size=0, Kernarg_Storage="gpu-coarse", Wave_Log_Storage="gpu-coarse")
            row.update(zip(capture.SIZES, [64, 1, 1, 64, 1, 1]))
            write_csv(path, [dict(row, Dispatch_Id=i, Duration_ns=ns) for i, ns in enumerate(durations, 1)])
            return path, capture.digest(order)

        single = self.root / "single"
        plan, runs = [], []
        for case, q in enumerate((2, 4), 1):
            plan.append(dict(case=case, source_case=case+2, benchmark="empty_kernel", axis="num_blocks", x=1,
                             parameters=dict(block_size=64, stream_index=q, vector_add_warmup="false")))
            for rep, durations in enumerate(raw, 1):
                directory = f"dispatch/empty_kernel/{case}/{rep}"
                trace(single / directory, q, durations[:1])
                runs.append(dict(case=case, rep=rep, trace_dir=directory, status="ok", traces=["clock_kernel_trace.csv"]))
        (single / "runs.jsonl").write_text("".join(json.dumps(row)+"\n" for row in runs))
        (single / "plan.json").write_text(json.dumps(plan))
        (single / "collection.json").write_text(json.dumps(dict(
            timer="wave-clock", repetitions=5, cpu_verification="on", benchmark_revision="c"*40)))

        for name, mode, binary, extra in [
            ("relaunch", "3_each", "a"*64, dict(launch_count=3)),
            ("sequences", "each_AAA_agent", "b"*64, dict(launch_sequence="AAA", fence_scope="agent")),
        ]:
            root = self.root / name
            cases, lineage = [], []
            for q in (2, 4):
                params = dict(num_blocks=1, block_size=64, stream_index=q, sync_mode="each", **extra)
                cases.append(params)
                for rep, durations in enumerate(raw, 1):
                    path, order = trace(root / f"1_64_{mode}_s{q}-r{rep}", q, durations)
                    lineage.append(dict(params, repetition=rep, source="native_three", measured_launch_count=3,
                                        trace_file=path.relative_to(root), trace_sha256=capture.digest(path),
                                        queue_order_sha256=order))
            write_csv(root / "lineage.csv", lineage)
            metadata = dict(gpu="MI300X", timer="wave-clock", cases=cases, repetitions=5,
                            vector_add_warmup=False, binary_sha256=binary)
            (root / "metadata.json").write_text(json.dumps(metadata))
        return index, self.root / f"{sha}.hsaco"

    def make_proof(self):
        proof = self.root / "sequences/fence-packet-check"
        proof.mkdir()
        checks = []
        combinations = product(("agent", "system", "default"), ("each", "end"), ("AAA", "ABA", "BAA"), (2, 4))
        for scope, mode, seq, q in combinations:
            log = proof / f"{scope}-{mode}-{seq}-s{q}.log"
            header = 0x1502 if scope == "system" else 0x0b02
            log.write_text(f"Dispatch Header = {header:#x}\n"*3)
            checks.append(dict(scope=scope, sync_mode=mode, launch_sequence=seq, stream_index=q,
                               headers=[header]*3, log=log.name, sha256=capture.digest(log)))
        verification = dict(binary_sha256="b"*64, vector_add_warmup=False, checks=checks)
        (proof / "verified.json").write_text(json.dumps(verification))
        return proof / "verified.json"

    def test_capture_directory_and_provenance(self):
        index, image = self.make_recordings()
        proof = self.make_proof()
        result = capture.build(self.root, self.root, pilot=True)
        self.assertEqual(result["collectors"], {
            "single": {"benchmark_revision": "c"*40},
            "relaunch": {"binary_sha256": "a"*64},
            "sequences": {"binary_sha256": "b"*64},
        })
        self.assertEqual([m["duration_ns"] for m in result["measurements"]], [[30]]*2 + [[30, 50, 30]]*4)
        self.assertEqual(len(result["images"]["_Z12empty_kernelv"]["files"]), 3)

        single = self.root / "single"
        log = single / "runs.jsonl"
        first = log.read_text().splitlines(keepends=True)[0]
        recording = self.root / "relaunch/1_64_3_each_s2-r1"
        for file, old, new in [
            (log, first, ""),
            (log, first, first*2),
            (single / "plan.json", '"source_case": 3', '"source_case": 1'),
            (self.root / "relaunch/metadata.json", "a"*64, "invalid"),
            (self.root / "relaunch/lineage.csv", capture.digest(recording / "queue_order.csv"), "0"*64),
            (self.root / "relaunch/lineage.csv", capture.digest(recording / "clock_kernel_trace.csv"), "0"*64),
            (proof, "b"*64, "c"*64),
            (proof, f'"headers": [{0x1502}', f'"headers": [{0x0b02}'),
            (index, "32 16", "64 16"),
            (image, "_Z12empty_kernelv", "wrong image"),
        ]:
            original = file.read_text()
            self.assertIn(old, original)
            file.write_text(original.replace(old, new, 1))
            with self.subTest(file=file, mutation=new), self.assertRaises(ValueError):
                capture.build(self.root, self.root, pilot=True)
            file.write_text(original)

    def test_cases_only_pilot_omits_unrecorded_binary_hashes(self):
        self.make_recordings()
        for name in ("relaunch", "sequences"):
            meta = self.root / name / "metadata.json"
            meta.with_name("cases.json").write_text(json.dumps(capture.load(meta)["cases"]))
            meta.unlink()
        with self.assertRaises(FileNotFoundError):
            capture.build(self.root, self.root)
        pilot = capture.build(self.root, self.root, pilot=True)
        self.assertEqual(pilot["collectors"], {"single": {"benchmark_revision": "c"*40}})

    def test_hosted_and_prebuilt_workers_use_only_clock_records(self):
        rows = streams.series(reference(self.configs), allow_pilot=True)
        case = rows[1]["cases"][0]
        task = SimpleNamespace(series=1, index=0, seconds_left=3600)
        packed = json.loads(json.dumps(slaim_batch.config(rows, task)))

        def launch(command, *, cwd, **kwargs):
            self.assertIn("-calibration-mode", command)
            self.assertIn("-stream-index=4", command)
            self.assertIn("-sync-mode=end", command)
            self.assertIn("-launch-sequence=ABA", command)
            self.assertIn("-fence-scope=system", command)
            manifest = json.loads(Path(command[-1].split("=", 1)[1]).read_text())
            self.assertEqual(manifest.pop("objects"), ".")
            for entry in manifest["launches"]:
                image = cwd / (entry["object_sha256"] + ".hsaco")
                self.assertEqual(image.read_text(), entry["kernel_symbol"])
            write_trace(cwd, manifest["launches"])
            return process

        with patch("workflow.simulated_launches", side_effect=AssertionError("CP fallback")), \
                patch("workflow.subprocess.Popen") as run:
            process = run.return_value
            process.__enter__.return_value.returncode = 0
            run.side_effect = launch
            for n, input_case in enumerate((case, packed)):
                result = workflow.run_case("empty_kernel", input_case, self.root / str(n), 60)
                if input_case is packed:
                    payload = dict(run="run", series=task.series, index=task.index, result=result, seconds=1)
                    result, state, _ = slaim_worker.unpack(json.loads(json.dumps(payload)), "run", task)
                    self.assertEqual(state, "complete")
                    self.assertEqual(result["timer"], streams.ABI)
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

    def test_corrupt_compressed_image_fails_only_its_case(self):
        case = streams.series(reference(self.configs), allow_pilot=True)[0]["cases"][0]
        image = next(iter(case["wave_clock"]["images"].values()))
        name, encoded = next(iter(image["files"].items()))
        raw = bytearray(base64.b64decode(encoded))
        raw[10] |= 0x06  # Reserved DEFLATE block type after the gzip header.
        image["files"][name] = base64.b64encode(raw).decode()
        with patch("workflow.subprocess.Popen") as run:
            result = workflow.run_case("empty_kernel", case, self.root / "corrupt", 60)
            run.assert_not_called()
        self.assertEqual(result["status"], "failed")
        self.assertIn("Invalid wave clock input", result["reason"])

    def test_reject_misordered_or_malformed_simulator_trace(self):
        case = streams.series(reference(self.configs), allow_pilot=True)[0]["cases"][0]
        clock = case["wave_clock"]
        write_trace(self.root, clock["launches"])
        self.assertEqual(streams.results(clock, self.root)["timer"], streams.ABI)
        with closing(sqlite3.connect(self.root / "timing.sqlite3")) as db:
            for change in (
                "LaunchID = 3", "LaunchID = 2.0", "ABI = 'wrong'", "Arch = 'gfx950'", "Kernel = 'wrong'",
                "SourceSHA256 = 'bad'", "ObjectSHA256 = 'bad'", "KernargStorage = 'cpu-coarse'",
                "WaveLogStorage = 'cpu-fine-grained-kernarg'", "GridX = 10", "GroupZ = 2",
                "PrivateSegmentSize = 8", "GroupSegmentSize = 1", "BeginTick = 0", "EndTick = 11",
                "EndTick = 10", "EndTick = 22", "DurationNS = 0", "DurationNS = 25", "DurationNS = 10",
                "DurationNS = NULL", "BeginTick = 2000000000000000000, EndTick = 2000000000000000010",
            ):
                with self.subTest(change=change):
                    db.execute(f'UPDATE "mgpusim$kernel_wave_spans" SET {change} WHERE LaunchID = 2')
                    db.commit()
                    with self.assertRaises(ValueError):
                        streams.results(clock, self.root)
                    write_trace(self.root, clock["launches"])
        for count in (0, 2, 4):
            write_trace(self.root, (clock["launches"]*2)[:count])
            with self.subTest(count=count), self.assertRaises(ValueError):
                streams.results(clock, self.root)

    def test_prebuilt_samples_support_calibration_on_all_platforms(self):
        def build(cmd, *, env, **kwargs):
            self.assertIn("-tags=calibration", cmd)
            self.assertEqual(cmd[-1], "./amd/samples/empty_kernel")
            self.assertEqual((env["GOOS"], env["GOARCH"]), platform)
            Path(cmd[cmd.index("-o")+1]).write_bytes(b"sample")

        args = SimpleNamespace(simulation_root=self.root)
        for target, platform in slaim_artifacts.TARGETS.items():
            with self.subTest(target=target), \
                    patch("slaim_artifacts.subprocess.check_output", side_effect=["head", b""]), \
                    patch("slaim_artifacts.subprocess.run", side_effect=build):
                data = slaim_artifacts.build(args, "head", "empty_kernel", target)
                self.assertEqual(gzip.decompress(data), b"sample")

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
            write_csv(path, rows)
            return capture.read_trace(path, cfg, images, self.root, "a"*64)

        self.assertEqual(read(data), [20, 40, 60])
        for change in (dict(Queue_Id=4), dict(Duration_ns=0), dict(Dispatch_Id=2), dict(Source_SHA256="c"*64),
                       dict(Wave_Log_Storage="cpu-fine"), dict(Kernel_Symbol="empty_kernel_b"), dict(Grid_Size_X=64)):
            with self.subTest(change=change), self.assertRaises(ValueError):
                read([dict(data[0], **change), *data[1:]])
        with self.assertRaises(ValueError):
            read(data[:-1])
