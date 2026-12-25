"""Check trace validation and the v1.2 release plan for atomic_operations."""

import csv
import gzip
import json
from collections import Counter
from hashlib import sha256
from pathlib import Path
from statistics import median
from tempfile import TemporaryDirectory
import unittest

from build_atomic_operations_reference import DIMS, OBJECT, ROOT, SAMPLE, build, clock_metadata, dispatch_time, read_measurements
from workflow import (case_points, matrix_batches, matrix_jobs, read_reference, reference_paths,
                      select_series, series_ids)


class AtomicOperationsTest(unittest.TestCase):
    def test_v12_plan(self):
        path = ROOT / "mi300x-atomic-operations.json.gz"
        self.assertIn(path, reference_paths("v1.2"))
        with gzip.open(path, "rt") as f:
            reference = json.load(f)
        self.assertEqual(reference["code_object_sha256"], sha256(OBJECT.read_bytes()).hexdigest())
        self.assertTrue(reference["vector_add_warmup"])
        complete = read_reference(reference_paths("v1.2"))
        scheduled = []
        for batch in matrix_batches(matrix_jobs(complete, None)):
            for job in batch["jobs"]:
                if job["sample"] == SAMPLE:
                    rows = select_series(complete, series_ids(job["series"]), job.get("part", "all"))
                    scheduled.extend(rows.values())
        self.assertCountEqual(scheduled, reference["series"])
        self.assertEqual(len(scheduled), 147)
        planned = build()
        self.assertEqual(len(planned), len(scheduled))
        patterns = Counter()
        for actual, template in zip(reference["series"], planned, strict=True):
            self.assertEqual(actual["parameters"], template["parameters"])
            self.assertEqual(actual["axis"], "ops_per_thread")
            self.assertEqual(actual["kind"], "micro")
            for case, blank in zip(actual["cases"], template["cases"], strict=True):
                patterns[actual["parameters"]["address_pattern"]] += 1
                self.assertEqual(case["x"], blank["x"])
                self.assertEqual(case["args"], blank["args"])
                self.assertEqual(case["repetitions"], 7)
                times = case["measured_ns"]
                self.assertEqual(len(times), 7)
                self.assertGreater(min(times), 0)
                signature = blank["launches"][0][:-1]
                self.assertEqual(case["launches"], [[*signature, median(times)]])
                result = {"status": "complete", "launches": [[*signature, 123]]}
                point, = case_points(actual, case, result)
                self.assertEqual(point["group"], "micro")
                self.assertEqual(point["values"], {"mi300x": median(times), "mgpusim": 123})
        self.assertEqual(patterns, dict(shared=63, private=63, strided=189, grouped=126))

    def test_rejects_partial_plan_or_missing_measurements(self):
        with self.assertRaisesRegex(ValueError, "441"):
            read_measurements(None, [])
        with self.assertRaisesRegex(ValueError, "incomplete"):
            build({(8, tuple(sorted(build()[0]["parameters"].items()))): {1: 12}})

    def test_clock_limits(self):
        domains = {f"GFX_{i}": dict(MIN_CLK=1680, MAX_CLK=1680, CLK=1400) for i in range(8)}
        with TemporaryDirectory() as tmp:
            log = Path(tmp) / "clocks.jsonl"

            def read():
                log.write_text("".join(json.dumps(dict(event=e, gpu="MI300X", requested_mhz=1680, domains=domains))
                                       + "\n" for e in ("applied", "before_restore")))
                return clock_metadata(log)

            self.assertEqual(read()["configured_gfx_mhz"], 1680)
            domains["GFX_7"]["MIN_CLK"] = 400
            with self.assertRaisesRegex(ValueError, "1680"):
                read()

    def test_trace_identity(self):
        signature = ["atomic_add_u32", 256, 1, 1, 256, 1, 1]
        warmer = ["bench_warmer_kernel()", 1, 1, 1, 1, 1, 1, 5, 10, 50]
        target = [*signature, 5, 60, 84]
        with TemporaryDirectory() as tmp:
            path = Path(tmp) / "trace.csv"

            def read(*records):
                with path.open("w", newline="") as stream:
                    writer = csv.writer(stream)
                    writer.writerow(["Kernel_Name", *DIMS, "Agent_Id", "Start_Timestamp", "End_Timestamp"])
                    writer.writerows(records)
                return dispatch_time(path.parent, [path.name], signature)

            self.assertEqual(read(warmer, target), 24)
            for malformed in ([target], [warmer, target, target], [warmer, [*target[:-3], 9, 60, 84]],
                              [warmer, [*target[:-2], 10, 84]], [warmer, [*target[:-1], 60]],
                              [warmer, ["atomic_add_u32_ret", *target[1:]]],
                              [warmer, [target[0], 512, *target[2:]]]):
                with self.assertRaises(ValueError):
                    read(*malformed)
