import argparse
import csv
from contextlib import redirect_stdout
import gzip
import hashlib
import io
import json
from pathlib import Path
import unittest
from unittest.mock import patch

from build_empty_kernel_relaunch_reference import (
    BENCHMARK, BLOCK_SIZES, CONFIGURATIONS, FENCE_CONFIGURATIONS,
    GRID_SIZES, LAUNCHES, PILOT_LAUNCHES,
    REPETITIONS, SEQUENCE_CONFIGURATIONS, SEQUENCE_KERNELS, build, validate_lineage, validate_scope_packets,
)
import workflow


class EmptyKernelRelaunchTest(unittest.TestCase):
    def test_default_release_plan_matches_all_recorded_relaunches(self):
        paths = workflow.REFERENCES
        sources = [path for path in paths if path.name == "mi300x-empty-kernel-relaunch.json.gz"]
        source, = sources
        with gzip.open(source, "rt") as stream:
            archive = json.load(stream)
        sample_file = source.with_name(archive["raw_input"]["name"])
        self.assertEqual(hashlib.sha256(sample_file.read_bytes()).hexdigest(), archive["raw_input"]["sha256"])
        with gzip.open(sample_file, "rt") as stream:
            samples = list(csv.DictReader(stream))
        self.assertEqual(len(samples), len(CONFIGURATIONS) * LAUNCHES * REPETITIONS)
        self.assertEqual(build(samples, LAUNCHES), archive["series"])
        lineage = archive["lineage"]
        lineage_file = source.with_name(lineage["name"])
        self.assertEqual(hashlib.sha256(lineage_file.read_bytes()).hexdigest(), lineage["sha256"])
        with gzip.open(lineage_file, "rt") as stream:
            counts = validate_lineage(csv.DictReader(stream), LAUNCHES)
        self.assertEqual(counts, {k: lineage[k] for k in counts})
        self.assertGreater(counts["prefix_repetitions"], 0)
        reference = workflow.read_reference(paths)
        args = argparse.Namespace(benchmark=None, tag="", run_id="test-empty-relaunch", version="test", revision="test")
        with patch.object(workflow.report_db, "dsn"), patch.object(workflow.report_db, "open_run") as sink:
            with redirect_stdout(io.StringIO()) as output:
                workflow.plan(reference, args)
        self.assertEqual(sink.call_args.args[2][BENCHMARK]["scaling_param"], "num_blocks")
        plan = json.loads(next(line.removeprefix("batches=") for line in output.getvalue().splitlines()
                               if line.startswith("batches=")))
        seen, legacy, fences, sequences = [], [], [], []
        for bucket in plan:
            for job in bucket["jobs"]:
                if job["sample"] != BENCHMARK:
                    continue
                for series_id in job["series"].split():
                    series = reference["series"][int(series_id)]
                    if series["benchmark"] != BENCHMARK:
                        continue
                    for case in series["cases"]:
                        parameters = series["parameters"]
                        if "launch_sequence" in parameters:
                            sequence, mode = parameters["launch_sequence"], parameters["sync_mode"]
                            blocks, size = case["x"], parameters["block_size"]
                            scope = parameters["fence_scope"]
                            sequences.append((blocks, size, mode, sequence, scope))
                            self.assertNotIn("launch_count", parameters)
                            self.assertEqual(case["args"], [f"-num-blocks={blocks}", f"-block-size={size}",
                                                            f"-sync-mode={mode}", f"-launch-sequence={sequence}",
                                                            f"-fence-scope={scope}"])
                            self.assertEqual([row[:-1] for row in case["launches"]],
                                             [[f"{SEQUENCE_KERNELS[letter]}()", blocks * size, 1, 1, size, 1, 1]
                                              for letter in sequence])
                            simulated = [(SEQUENCE_KERNELS[letter], *row[1:-1], 20 + i)
                                         for i, (letter, row) in enumerate(zip(sequence, case["launches"], strict=True))]
                            points = workflow.case_points(series, case, dict(status="complete", launches=simulated))
                            self.assertEqual([p["values"]["mgpusim"] for p in points], [20, 21, 22])
                            if sequence != "AAA":
                                wrong_order = [simulated[1], simulated[0], simulated[2]]
                                swapped = workflow.case_points(series, case, dict(status="complete", launches=wrong_order))
                                self.assertTrue(all(p["values"]["mgpusim"] is None for p in swapped))
                            continue
                        if "release_fence" in parameters:
                            blocks = case["x"]
                            size, mode = parameters["block_size"], parameters["sync_mode"]
                            scope = parameters["release_fence"]
                            fences.append((blocks, size, mode, scope))
                            self.assertEqual(case["args"], ["-num-blocks=1", "-block-size=128",
                                                            "-launch-count=3", f"-sync-mode={mode}",
                                                            f"-release-fence={scope}"])
                            self.assertEqual(len(case["launches"]), LAUNCHES)
                            continue
                        if parameters.get("launch_count") != LAUNCHES:
                            self.assertEqual(len(case["launches"]), 1)
                            legacy.append((case["x"], series["parameters"]["block_size"]))
                            continue
                        blocks, size, mode = case["x"], series["parameters"]["block_size"], series["parameters"]["sync_mode"]
                        seen.append((blocks, size, mode))
                        self.assertEqual(case["args"], [f"-num-blocks={blocks}", f"-block-size={size}",
                                                       "-launch-count=3", f"-sync-mode={mode}"])
                        self.assertEqual(len(case["launches"]), LAUNCHES)
                        self.assertTrue(all(r[:-1] == ["empty_kernel()", blocks * size, 1, 1, size, 1, 1]
                                            for r in case["launches"]))
                        simulated = [("empty_kernel", *hw[1:-1], 20 + i)
                                     for i, hw in enumerate(case["launches"])]
                        points = workflow.case_points(series, case, dict(status="complete", launches=simulated))
                        self.assertEqual([p["values"]["mgpusim"] for p in points], list(range(20, 20 + LAUNCHES)))
                        self.assertEqual([p["values"]["mi300x"] for p in points], [r[-1] for r in case["launches"]])
                        incomplete = workflow.case_points(series, case, dict(status="complete", launches=simulated[:-1]))
                        self.assertTrue(all(p["values"]["mgpusim"] is None for p in incomplete))
        self.assertCountEqual(seen, [(blocks, size, mode)
                                     for blocks in GRID_SIZES for size in BLOCK_SIZES for mode in ["each", "end"]])
        self.assertEqual(len(seen), 272)
        self.assertCountEqual(fences, FENCE_CONFIGURATIONS)
        self.assertCountEqual(sequences, SEQUENCE_CONFIGURATIONS)
        self.assertCountEqual(legacy, [(blocks, size)
                                       for blocks in [*GRID_SIZES, 500000, 1000000, 2097152] for size in BLOCK_SIZES])

    def test_explicit_fence_reference_matches_packet_trace(self):
        source, = [path for path in workflow.REFERENCES if path.name == "mi300x-empty-kernel-release-fence.json.gz"]
        with gzip.open(source, "rt") as stream:
            archive = json.load(stream)
        sample_file = source.with_name(archive["raw_input"]["name"])
        self.assertEqual(hashlib.sha256(sample_file.read_bytes()).hexdigest(), archive["raw_input"]["sha256"])
        with gzip.open(sample_file, "rt") as stream:
            samples = list(csv.DictReader(stream))
        self.assertEqual(len(samples), len(FENCE_CONFIGURATIONS) * LAUNCHES * REPETITIONS)
        self.assertEqual(build(samples, LAUNCHES, fence_sweep=True), archive["series"])
        for row in archive["series"]:
            case, = row["cases"]
            simulated = [("empty_kernel", *hw[1:-1], 20 + i) for i, hw in enumerate(case["launches"])]
            points = workflow.case_points(row, case, dict(status="complete", launches=simulated))
            self.assertEqual([p["values"]["mgpusim"] for p in points], [20, 21, 22])
            self.assertEqual([p["values"]["mi300x"] for p in points], [r[-1] for r in case["launches"]])
        samples[0] = {**samples[0], "header": "0"}
        with self.assertRaisesRegex(ValueError, "inconsistent AQL packet"):
            build(samples, LAUNCHES, fence_sweep=True)

    def test_scoped_sequence_reference_matches_raw_dispatches(self):
        source, = [path for path in workflow.REFERENCES if path.name == "mi300x-empty-kernel-sequences.json.gz"]
        with gzip.open(source, "rt") as stream:
            archive = json.load(stream)
        sample_file = source.with_name(archive["raw_input"]["name"])
        self.assertEqual(hashlib.sha256(sample_file.read_bytes()).hexdigest(), archive["raw_input"]["sha256"])
        asset = source.parents[3] / "amd/benchmarks/microbench/emptykernel/kernels_sequence_gfx942.hsaco"
        self.assertEqual(hashlib.sha256(asset.read_bytes()).hexdigest(), archive["measured_code_object_sha256"])
        packet_entry = archive["scope_packet_check"]
        packet_file = source.with_name(packet_entry["name"])
        self.assertEqual(hashlib.sha256(packet_file.read_bytes()).hexdigest(), packet_entry["sha256"])
        with gzip.open(packet_file, "rt") as stream:
            packets = json.load(stream)
        validate_scope_packets(packets, archive["measured_executable_sha256"])
        packets["checks"][0]["headers"][0] ^= 0x1000
        with self.assertRaisesRegex(ValueError, "unexpected HIP scope"):
            validate_scope_packets(packets, archive["measured_executable_sha256"])
        with gzip.open(sample_file, "rt") as stream:
            samples = list(csv.DictReader(stream))
        self.assertEqual(len(samples), len(SEQUENCE_CONFIGURATIONS) * LAUNCHES * REPETITIONS)
        self.assertEqual(build(samples, LAUNCHES, sequence_sweep=True), archive["series"])
        lineage = archive["lineage"]
        lineage_file = source.with_name(lineage["name"])
        self.assertEqual(hashlib.sha256(lineage_file.read_bytes()).hexdigest(), lineage["sha256"])
        with gzip.open(lineage_file, "rt") as stream:
            counts = validate_lineage(csv.DictReader(stream), LAUNCHES, sequence_sweep=True)
        self.assertEqual(counts["prefix_repetitions"], 0)
        self.assertEqual(counts["direct_repetitions"], len(SEQUENCE_CONFIGURATIONS) * REPETITIONS)
        self.assertEqual(counts, {k: lineage[k] for k in counts})
        first = samples[0]
        first["kernel"] = "empty_kernel_b" if first["kernel"] == "empty_kernel" else "empty_kernel"
        with self.assertRaisesRegex(ValueError, "unexpected kernel for sequence"):
            build(samples, LAUNCHES, sequence_sweep=True)

    def test_prior_five_launch_input_can_still_be_read(self):
        rows = []
        for blocks, size in [(1, 128), (2, 256)]:
            for mode in ["each", "end"]:
                for rep in range(1, REPETITIONS + 1):
                    for launch in range(1, PILOT_LAUNCHES + 1):
                        start = launch * 100
                        rows.append(dict(num_blocks=blocks, block_size=size, sync_mode=mode,
                                         repetition=rep, launch_count=PILOT_LAUNCHES, launch=launch,
                                         start_ns=start, end_ns=start + 20, duration_ns=20,
                                         gap_ns="" if launch == 1 else 80, dispatch_id=launch,
                                         queue_id="queue", agent_id="device"))
        series = build(rows)
        self.assertEqual(len(series), 4)
        self.assertTrue(all(len(s["cases"]) == 1 and len(s["cases"][0]["launches"]) == 5 for s in series))
        with self.assertRaisesRegex(ValueError, "incomplete"):
            build(rows[:-1])
