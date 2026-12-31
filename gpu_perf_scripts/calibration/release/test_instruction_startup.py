"""Verify both instruction-startup controls enter the release plan and pair correctly."""

import gzip
import hashlib
import json
from pathlib import Path
import unittest

from build_instruction_startup_reference import (
    CONDITIONERS,
    GEOMETRY,
    PAGE_CHASE,
    PASSES,
    REGION_COUNTS,
    REGION_SPACINGS,
    STARTUP,
    TARGET,
)
from workflow import matrix_jobs, paired_timings, read_reference, reference_paths


class InstructionStartupTest(unittest.TestCase):
    def test_hardware_reference_and_release_plan(self):
        path = next(path for path in reference_paths("v1.2") if path.name == "mi300x-instruction-startup.json.gz")
        root = path.parents[3]
        samples = root / "amd/benchmarks/microbench"
        with gzip.open(path, "rt") as source:
            reference = json.load(source)
        paths = {
            STARTUP: samples / "instructionstartup/instruction_startup.hsaco",
            PAGE_CHASE: samples / "instructionpointerchase/instruction_page_chase.hsaco",
        }
        for name, code_object in paths.items():
            self.assertEqual(hashlib.sha256(code_object.read_bytes()).hexdigest(), reference["code_objects"][name])

        historical = read_reference(reference_paths("v1.2"))
        plan_ids = {int(ident) for job in matrix_jobs(historical, None) for ident in job["series"].split()}
        observed = {STARTUP: set(), PAGE_CHASE: {}}
        for ident, row in enumerate(historical["series"]):
            benchmark = row["benchmark"]
            if benchmark not in observed:
                continue
            self.assertIn(ident, plan_ids)
            self.assertEqual(row["sample"], benchmark)
            for case in row["cases"]:
                self.assertEqual(case["repetitions"], 7)
                self.assertEqual(len(case["measured_ns"]), 7)
            if benchmark == STARTUP:
                conditioner = row["parameters"]["conditioner"]
                observed[STARTUP].add(conditioner)
                case, = row["cases"]
                self.assertEqual(case["setup_launches"], [[CONDITIONERS[conditioner], *GEOMETRY]])
                self.assertEqual(case["launches"][0][:-1], [TARGET, *GEOMETRY])
                setup = [*case["setup_launches"][0], 100]
                target = [TARGET, *GEOMETRY, 150]
                demangled = {setup[0]: setup[0], TARGET: TARGET}
                self.assertEqual(paired_timings(STARTUP, case["launches"], [setup, target], demangled,
                                               case["setup_launches"]), [150])
                self.assertEqual(paired_timings(STARTUP, case["launches"], [target], demangled,
                                               case["setup_launches"]), [None])
            else:
                key = (row["parameters"]["region_spacing_bytes"], row["parameters"]["passes"])
                self.assertNotIn(key, observed[PAGE_CHASE])
                observed[PAGE_CHASE][key] = tuple(case["x"] for case in row["cases"])

        self.assertEqual(observed[STARTUP], set(CONDITIONERS))
        self.assertEqual(observed[PAGE_CHASE], {
            (spacing, passes): REGION_COUNTS for spacing in REGION_SPACINGS for passes in PASSES
        })


if __name__ == "__main__":
    unittest.main()
