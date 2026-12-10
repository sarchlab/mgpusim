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

from build_empty_kernel_relaunch_reference import BENCHMARK, REPETITIONS, build
from build_empty_kernel_relaunch_reference import PILOT_CONFIGURATIONS as CONFIGURATIONS
from build_empty_kernel_relaunch_reference import PILOT_LAUNCHES as LAUNCHES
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
        self.assertEqual(build(samples), archive["series"])
        reference = workflow.read_reference(paths)
        args = argparse.Namespace(benchmark=None, tag="", run_id="test-empty-relaunch", version="test", revision="test")
        with patch.object(workflow.report_db, "dsn"), patch.object(workflow.report_db, "open_run") as sink:
            with redirect_stdout(io.StringIO()) as output:
                workflow.plan(reference, args)
        self.assertEqual(sink.call_args.args[2][BENCHMARK]["scaling_param"], "num_blocks")
        plan = json.loads(next(line.removeprefix("batches=") for line in output.getvalue().splitlines()
                               if line.startswith("batches=")))
        seen = []
        for bucket in plan:
            for job in bucket["jobs"]:
                if job["sample"] != BENCHMARK:
                    continue
                for series_id in job["series"].split():
                    series = reference["series"][int(series_id)]
                    for case in series["cases"]:
                        if series["parameters"].get("launch_count") != LAUNCHES:
                            self.assertEqual(len(case["launches"]), 1)
                            continue
                        seen.append((case["x"], series["parameters"]["block_size"], series["parameters"]["sync_mode"]))
                        self.assertEqual(len(case["launches"]), LAUNCHES)
                        simulated = [("empty_kernel", *hw[1:-1], 20 + i)
                                     for i, hw in enumerate(case["launches"])]
                        points = workflow.case_points(series, case, dict(status="complete", launches=simulated))
                        self.assertEqual([p["values"]["mgpusim"] for p in points], list(range(20, 25)))
                        self.assertEqual([p["values"]["mi300x"] for p in points], [r[-1] for r in case["launches"]])
                        incomplete = workflow.case_points(series, case, dict(status="complete", launches=simulated[:-1]))
                        self.assertTrue(all(p["values"]["mgpusim"] is None for p in incomplete))
        self.assertCountEqual(seen, CONFIGURATIONS)
