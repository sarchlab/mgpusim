"""Hardware archive, release scheduling and per-dispatch comparison tests."""

import gzip
import hashlib
import json
from pathlib import Path
import unittest
from unittest.mock import patch

import build_empty_wave_sequence_reference as wave
import pool_db
import pool_plan
import pool_worker
import workflow


SOURCE = Path(__file__).with_name("mi300x-empty-wave-sequence.json.gz")


class EmptyWaveSequenceTest(unittest.TestCase):
    def test_simulated_object_matches_the_verified_single_instruction_kernel(self):
        # Recheck the empty_kernel symbol (size 4, s_endpgm) before updating this digest.
        asset = SOURCE.parents[3] / "amd/benchmarks/microbench/emptykernel/kernels_gfx942.hsaco"
        self.assertEqual(hashlib.sha256(asset.read_bytes()).hexdigest(),
                         "f9da4e109b43762857ca4c78e3f5f8d9891cf3607d6da7cb177cf3a4b0ecf076")

    def test_rebuild_checked_in_medians(self):
        with gzip.open(SOURCE, "rt") as file:
            archive = json.load(file)
        samples = SOURCE.with_name(archive["raw_input"]["name"])
        lineage = SOURCE.with_name(archive["lineage"]["name"])
        self.assertEqual(wave.build(samples, lineage), archive)
        self.assertEqual(archive["source_revision"], "85d80138bdfda773a4552320a42ae76980b64ad3")
        with self.assertRaisesRegex(ValueError, "dispatch archive"):
            wave.build(SOURCE, lineage)

    @patch.object(wave, "LAUNCHES", 2)
    def test_ordered_complete_dispatches(self):
        first = dict(sync_mode="each", repetition=1, launch=1, launch_count=2, num_blocks=1,
                     block_size=64, agent_id="Agent 1", queue_id="1", dispatch_id=6, start_ns=100,
                     end_ns=560, duration_ns=460, gap_ns="")
        second = dict(first, launch=2, dispatch_id=7, start_ns=559, end_ns=1200, duration_ns=641, gap_ns=-1)
        self.assertEqual(wave.durations(iter([first, second]), "each", 1), [460, 641])
        for change in (dict(sync_mode="end"), dict(repetition=2), dict(launch=1), dict(num_blocks=2),
                       dict(block_size=32), dict(launch_count=1), dict(dispatch_id=6), dict(queue_id="2"),
                       dict(agent_id="Agent 2"), dict(duration_ns=0), dict(gap_ns=1)):
            with self.subTest(change=change), self.assertRaises(ValueError):
                wave.durations(iter([first, dict(second, **change)]), "each", 1)
        with self.assertRaises(ValueError):
            wave.durations(iter([first]), "each", 1)

    def test_release_queue_and_report_preserve_modes_and_ordinals(self):
        self.assertIn(SOURCE, workflow.REFERENCES)
        self.assertNotIn(SOURCE, workflow.reference_paths("v1.2-original"))
        selected = pool_plan.select(workflow.read_reference([SOURCE]), "empty_wave_sequence")
        tasks = list(pool_plan.tasks(selected))
        self.assertEqual(len(tasks), 2)
        self.assertNotEqual(tasks[0][3], tasks[1][3])  # fingerprints
        self.assertNotEqual(tasks[0][4], tasks[1][4])  # skip families
        definitions = workflow.benchmark_definitions(selected.values())
        self.assertEqual(set(definitions), {"empty_wave_sequence"})
        definition = definitions["empty_wave_sequence"]
        self.assertEqual(definition["scaling_param"], "launch_count")
        for row, mode in zip(tasks, ["each", "end"], strict=True):
            series = selected[row[0]]
            self.assertEqual(series["sample"], "empty_kernel")
            self.assertEqual(row[5], [16384])
            case, = series["cases"]
            self.assertEqual(case["args"], ["-num-blocks=1", "-block-size=64",
                                            "-launch-count=16384", f"-sync-mode={mode}"])
            self.assertEqual(case["repetitions"], 7)
            self.assertEqual(len(case["launches"]), 16384)
            simulated = [("empty_kernel", 64, 1, 1, 64, 1, 1, k) for k in range(1, 16385)]
            task = pool_db.Task(*row[:3], None, None, 30000, True)
            result = dict(status="complete", launches=simulated)
            _, points, outcome, _ = pool_worker.paired_record(task, series, definition, result, "complete", 1)
            self.assertEqual(outcome, "complete")
            for i, (point, launch) in enumerate(zip(points, case["launches"], strict=True), start=1):
                self.assertEqual(point["benchmark"], "empty_wave_sequence")
                self.assertEqual(point["group"], "micro")
                self.assertEqual(point["x"], 16384)
                self.assertEqual(point["non_scaling_params"], dict(num_blocks=1, block_size=64, sync_mode=mode))
                self.assertEqual(point["launch"], dict(kernel="empty_wave", index=i))
                self.assertEqual(point["values"], dict(mi300x=launch[-1], mgpusim=i))

    def test_matching_is_scoped_and_rejects_partial_sequences(self):
        series = workflow.read_reference([SOURCE])["series"][0]
        case = dict(series["cases"][0], launches=series["cases"][0]["launches"][:2])
        good = ("empty_kernel", 64, 1, 1, 64, 1, 1, 600)
        self.assertFalse(workflow.same_dispatch(case["launches"][0], good, {"empty_kernel": "empty_kernel"},
                                                benchmark="empty_kernel"))
        for launches in ([good], [good] * 3, [("other", *good[1:]), good], [good, ("empty_kernel", 32, *good[2:])]):
            points = workflow.case_points(series, case, dict(status="complete", launches=launches))
            self.assertEqual([p["values"]["mgpusim"] for p in points], [None, None])
            self.assertTrue(all(p["statuses"]["mgpusim"]["state"] == "unsupported" for p in points))
