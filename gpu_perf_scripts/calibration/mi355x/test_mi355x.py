import csv
import gzip
import hashlib
import json
import tempfile
import unittest
from collections import Counter
from pathlib import Path
from unittest.mock import patch

import numpy as np

import build_reference as ref
import kernels


class ReductionTest(unittest.TestCase):
    def test_clock_integral_and_coverage(self):
        clocks = ref.Clocks([(0, 1000.), (100, 2000.), (200, 1000.)])
        start = np.array([[50, 110]])
        end = np.array([[150, 120]])
        estimate = clocks.estimate(start, end)
        # 100 ns at mean 1750 MHz plus 10 ns at mean 1850 MHz.
        self.assertEqual(estimate["estimated_cycles"], 193.5)
        self.assertEqual(estimate["normalized_ns_1875mhz"], 103.2)
        self.assertEqual(estimate["observations"], 1)
        self.assertEqual(estimate["sampled_dispatches"], 1)
        self.assertAlmostEqual(estimate["time_fraction_hit"], 100/110)
        with self.assertRaises(ValueError):
            clocks.estimate(start - 100, end)

    def test_median_by_dispatch_not_by_repetition(self):
        shape = ("target()", 128, 1, 1, 64, 1, 1)
        case = {"case": 42, "launches": [[*shape, 999]] * 2, "x": 2, "args": []}
        runs = {i: i for i in range(1, 8)}
        clocks = ref.Clocks([(0, 2000.), (1000, 2000.)])

        def events(rep, *_):
            durations = [(10, 80)] * 3 + [(80, 10)] * 3 + [(10, 10)]
            a, b = durations[rep-1]
            return [(1, shape, (), 1, 1+a), (2, shape, (), 100, 100+b)]

        with patch.object(ref, "trace", events):
            result = ref.reduce_case("bench", case, 1, runs, clocks, {})
            self.assertEqual([row[-1] for row in result["launches"]], [10, 10])
            self.assertEqual(result["clock_estimate"]["estimated_cycles"], 40)
            del runs[1]
            with self.assertRaises(ValueError):
                ref.reduce_case("bench", case, 1, runs, clocks, {})

    def test_order_primer_and_warmup(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "kernel_trace.csv"
            (Path(tmp) / "agent_info.csv").write_text("Node_Id,Name,Product_Name\n1,gfx950,AMD Instinct MI355X\n")
            fields = ["Kernel_Name", "Agent_Id", "Queue_Id", "Dispatch_Id", "Start_Timestamp", "End_Timestamp",
                      *ref.DIMS, *ref.RESOURCES]
            expected = [("target()", 64, 1, 1, 64, 1, 1)]
            with path.open("w", newline="") as f:
                writer = csv.writer(f)
                writer.writerow(fields)
                for name, i, start in [("target()", 3, 40), ("target()", 2, 50)]:
                    writer.writerow([name, "Agent 1", 1, i, start, start+10, *expected[0][1:], *([0]*5)])
            with self.assertRaisesRegex(ValueError, "warmup"):
                ref.trace(path, "pointer_chasing_scalar", expected)
            with path.open("a", newline="") as f:
                csv.writer(f).writerow(["bench_warmer_kernel()", "Agent 1", 1, 1, 1, 10])
            self.assertEqual([e[0] for e in ref.trace(path, "bench", expected)], [2, 3])
            self.assertEqual([e[0] for e in ref.trace(path, "pointer_chasing_scalar", expected)], [3])


class FixtureTest(unittest.TestCase):
    def test_overlap_and_clock_quality(self):
        with gzip.open(ref.HERE / "reference.json.gz") as f:
            data = json.load(f)
        templates = {}
        for name in ref.TEMPLATES:
            with gzip.open(ref.HERE.parent / "release" / f"mi300x-{name}.json.gz") as f:
                for series in json.load(f)["series"]:
                    for case in series["cases"]:
                        templates[case["case"]] = (series["sample"], case)
        matches, tiers = Counter(), Counter()
        launches = sampled = observations = 0
        for series in data["series"]:
            for case in series["cases"]:
                sample, template = templates.pop(case["case"])
                if sample == "cache_latency":
                    sample = "pointer_chasing_scalar"
                self.assertEqual((series["sample"], case["args"], case["x"]),
                                 (sample, template["args"], template["x"]))
                expected = [tuple(l[:-1]) for l in template["launches"]]
                observed = [tuple(l[:-1]) for l in case["launches"]]
                result = ref.grid_match(series["benchmark"], expected, observed)
                self.assertEqual(case["mi300x_match"], result)
                self.assertEqual(case["repetitions"], 7)
                durations = [l[-1] for l in case["launches"]]
                self.assertGreater(min(durations), 0)
                estimate = case["clock_estimate"]
                self.assertAlmostEqual(estimate["estimated_cycles"] * 1000 / 1875,
                                       estimate["normalized_ns_1875mhz"], delta=.001)
                self.assertAlmostEqual(estimate["estimated_cycles"] * 1000 / sum(durations),
                                       estimate["effective_mhz"], delta=.002)
                matches[result] += 1
                tiers[series["kind"]] += 1
                launches += len(durations)
                sampled += estimate["sampled_dispatches"]
                observations += estimate["observations"]
        self.assertFalse(templates)
        self.assertEqual(matches, {"exact": 3045, "different_grid": 11})
        self.assertEqual(tiers, {"micro": 1017, "full": 2039})
        self.assertEqual((launches, sampled, observations), (455486, 4992, 12473))

    def test_resource_column_order_and_width(self):
        with gzip.open(ref.HERE / "reference.json.gz") as f:
            data = json.load(f)
        data["series"] = [s for s in data["series"] if s["benchmark"] == "memory_bandwidth"]
        columns = data["resource_columns"]
        columns[0], columns[2] = columns[2], columns[0]
        with self.assertRaisesRegex(ValueError, "resource columns"):
            kernels.reports(ref.HERE, data)
        data["resource_columns"] = ref.RESOURCES
        data["trace_resources"]["memory_bandwidth"]["__amd_rocclr_copyBuffer"].pop()
        with self.assertRaisesRegex(ValueError, "resource count"):
            kernels.reports(ref.HERE, data)

    def test_timed_symbols_and_checked_in_digests(self):
        with gzip.open(ref.HERE / "reference.json.gz") as f:
            data = json.load(f)
        tiers = {s["benchmark"]: 1 if s["kind"] == "micro" else 2 for s in data["series"]}
        expected = {(name, symbol) for name, symbols in data["trace_resources"].items() for symbol in symbols}
        with (ref.HERE / "kernels.tsv").open() as f:
            for row in csv.DictReader(f, delimiter="\t"):
                name = row["benchmark"]
                expected.remove((name, row["kernel"]))
                if name == "memory_bandwidth":
                    self.assertEqual(row["unequal_fields"], "runtime_only")
                    self.assertFalse(row["object_sha256"])
                    continue
                image = kernels.object_path(name, tiers[name]).read_bytes()
                self.assertEqual(row["object_sha256"], hashlib.sha256(image).hexdigest())
                self.assertIn(row["elf_symbol"].encode() + b".kd\x00", image)
        self.assertFalse(expected)


if __name__ == "__main__":
    unittest.main()
