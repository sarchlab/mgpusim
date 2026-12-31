import gzip
import hashlib
import json
import unittest
from itertools import product
from pathlib import Path
from statistics import median

from build_instruction_pointer_chase_reference import (
    BENCHMARK,
    GEOMETRY,
    ORDERS,
    PASSES,
    TARGET_BLOCKS,
)
from workflow import matrix_jobs, read_reference, reference_paths


class InstructionPointerChaseTest(unittest.TestCase):
    def test_v12_release_jobs_cover_each_measured_case(self):
        reference = read_reference(reference_paths("v1.2"))
        series_ids = {
            int(series_id)
            for job in matrix_jobs(reference, None)
            if job["sample"] == BENCHMARK
            for series_id in job["series"].split()
        }
        found = []
        for index in series_ids:
            series = reference["series"][index]
            self.assertEqual(series["benchmark"], BENCHMARK)
            self.assertEqual(series["kind"], "micro")
            self.assertEqual(series["axis"], "target_blocks")
            order = series["parameters"]["target_order"]
            passes = series["parameters"]["passes"]
            for case in series["cases"]:
                blocks = case["x"]
                found.append((order, passes, blocks))
                self.assertEqual(
                    case["args"],
                    [f"-target-blocks={blocks}", f"-target-order={order}", f"-passes={passes}"],
                )
                measured = case["measured_ns"]
                self.assertEqual(len(measured), 7)
                self.assertTrue(all(duration > 0 for duration in measured))
                self.assertEqual(case["launches"], [
                    [f"{BENCHMARK}_{blocks}_{order}", *GEOMETRY, median(measured)]
                ])
        self.assertCountEqual(found, list(product(ORDERS, PASSES, TARGET_BLOCKS)))

    def test_checked_in_object_matches_the_measurement(self):
        path = next(path for path in reference_paths("v1.2") if path.name == "mi300x-instruction-pointer-chase.json.gz")
        with gzip.open(path, "rt") as stream:
            reference = json.load(stream)
        root = Path(__file__).resolve().parents[3]
        code = root / "amd/benchmarks/microbench/instructionpointerchase/instruction_pointer_chase.hsaco"
        self.assertEqual(reference["code_object_sha256"], hashlib.sha256(code.read_bytes()).hexdigest())


if __name__ == "__main__":
    unittest.main()
