"""The memory-level bandwidth reference rebuilds from its traces and enters the release plan once."""

import gzip
from hashlib import sha256
import json
from contextlib import redirect_stdout
import io
import tempfile
from pathlib import Path
from statistics import median
import unittest
from unittest.mock import patch

import build_memory_level_clock_reference as clock
from build_memory_level_bandwidth_reference import (
    CORE_WORKGROUPS, GROUP_SIZE, HEADLINE, PASSES, SAMPLE, SECONDS_PER_MIB, WORKING_SETS_MIB, build_series,
    case_mib, configurations, provenance, readings, series_cost, series_order, source_bytes, symbol, tier,
)
from build_reference import write
from workflow import (
    BUDGET_SECONDS, REFERENCES, benchmark_definitions, matrix_batches, matrix_jobs, read_reference, reference_paths,
)

ROOT = Path(__file__).parent
REFERENCE = ROOT / "mi300x-memory-level-bandwidth.json.gz"


class MemoryLevelBandwidthReferenceTests(unittest.TestCase):
    def test_checked_in_traces_rebuild_reference(self):
        with gzip.open(REFERENCE, "rt") as source:
            reference = json.load(source)
        collection = reference["collection"]
        path = ROOT / "memory-level-bandwidth" / (collection["source"] + ".gz")
        self.assertEqual(sha256(source_bytes(path)).hexdigest(), collection["sha256"])
        self.assertEqual(build_series(readings(path)), reference["series"])
        self.assertEqual(len(list(readings(path))), 7 * 3240)
        with tempfile.TemporaryDirectory() as directory, redirect_stdout(io.StringIO()):
            rebuilt = Path(directory) / REFERENCE.name
            write(rebuilt, {**provenance(path, reference["benchmark_revision"], reference["collection_revision"]),
                            "series": build_series(readings(path))})
            # Compare the JSON, not the archive: gzip.compress(mtime=0) writes a different OS byte on 3.11-3.12.
            self.assertEqual(gzip.decompress(rebuilt.read_bytes()), gzip.decompress(REFERENCE.read_bytes()))

    def test_rejects_invalid_repetitions(self):
        key = next(configurations())
        operation, policy, burst, groups, mib, passes = key
        rows = [dict(operation=operation, cache_policy=policy, burst=burst, workgroups=groups,
                     working_set_mib=mib, passes=passes, repetition=i, kernel=symbol(operation, burst, policy),
                     grid_x=groups * GROUP_SIZE, workgroup_x=GROUP_SIZE, start_ns=100, end_ns=100 + i, ns=i)
                for i in range(1, 8)]
        other_policy = "default" if policy == "device_scope" else "device_scope"
        invalid = {
            "missing": rows[:-1],
            "duplicate": [*rows[:-1], rows[0]],
            "duration": [*rows[:-1], dict(rows[-1], end_ns=200)],
            "symbol": [*rows[:-1], dict(rows[-1], kernel=symbol(operation, burst, other_policy))],
            "geometry": [*rows[:-1], dict(rows[-1], grid_x=2 * groups * GROUP_SIZE)],
        }
        with patch("build_memory_level_bandwidth_reference.configurations", return_value=[key]):
            self.assertEqual(len(build_series(rows)), 1)
            for name, case in invalid.items():
                with self.subTest(name), self.assertRaises(ValueError):
                    build_series(case)

    def test_series_order_is_tiered(self):
        order = series_order()
        self.assertEqual(len(set(order)), len(order), 1080)
        self.assertEqual([tier(key) for key in order], sorted(tier(key) for key in order))
        self.assertCountEqual(order[:120], [(*variant, groups, mib) for variant in HEADLINE
                                            for groups in CORE_WORKGROUPS for mib in WORKING_SETS_MIB])
        self.assertTrue(all(key[2] == 8 for key in order[540:]))

    def test_jobs_share_tier_one_and_finish_its_first_two_passes(self):
        reference = read_reference(REFERENCES)
        jobs = [[reference["series"][int(i)]["parameters"] for i in job["series"].split()]
                for job in matrix_jobs(reference, None) if job["sample"] == SAMPLE]
        self.assertEqual(len(jobs), 19)
        first = [[tuple(params.values()) for params in job if tier(tuple(params.values())) == 0] for job in jobs]
        costs = [sum(map(series_cost, keys)) for keys in first]
        self.assertLessEqual(max(costs) - min(costs), max(map(series_cost, sum(first, []))))
        unfinished = []
        for keys in first:
            seconds = 0
            for key in keys:
                for passes in PASSES:
                    seconds += case_mib(key[4], passes) * SECONDS_PER_MIB
                    if seconds > BUDGET_SECONDS:
                        unfinished.append((key[4], passes))
        self.assertTrue(all(passes == 4 and mib >= 320 for mib, passes in unfinished), unfinished)

    def test_wave_clock_times_come_from_the_checked_in_readings(self):
        with gzip.open(REFERENCES[0], "rt") as source:
            series = json.load(source)["series"]
        measured = clock.readings(clock.READINGS)
        rows = [row for row in series if row["benchmark"] == SAMPLE]
        self.assertEqual(list(clock.replace(rows, measured)), rows)
        cases = {(*row["parameters"].values(), case["x"]): case for row in rows for case in row["cases"]}
        self.assertEqual((len(rows), len(cases)), (120, 240))
        self.assertCountEqual(cases, clock.CONFIGURATIONS)
        for key, case in cases.items():
            operation, policy, burst, groups, _, _ = key
            self.assertEqual(case["launches"], [[symbol(operation, burst, policy), groups * GROUP_SIZE, 1, 1,
                                                 GROUP_SIZE, 1, 1, median(measured[key][1])]])
        # The report charts the slope over passes, which needs both counts in every series.
        self.assertTrue(all([case["x"] for case in row["cases"]] == [1, 4] for row in rows))
        definition = benchmark_definitions(rows)[SAMPLE]
        self.assertEqual((definition["scaling_param"], definition["promote"]), ("passes", "workgroups"))

        key = clock.CONFIGURATIONS[0]
        with self.assertRaisesRegex(ValueError, "another kernel"):
            list(clock.replace(rows, {**measured, key: (("0" * 64, "0" * 64), measured[key][1])}))
        with self.assertRaisesRegex(ValueError, "lacks measured"):
            list(clock.replace(rows[1:], measured))

    def test_wave_clock_readings_must_be_complete(self):
        lines = gzip.decompress(clock.READINGS.read_bytes()).decode().splitlines(keepends=True)
        self.assertEqual(len(lines), 1 + 5 * 240)
        for name, text in {"missing": lines[:-1], "duplicate": [*lines[:-1], lines[1]]}.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as directory:
                path = Path(directory) / "readings.csv.gz"
                path.write_bytes(gzip.compress("".join(text).encode()))
                with self.assertRaises(ValueError):
                    clock.readings(path)

    def test_v12_plan_runs_each_configuration_once_in_order(self):
        self.assertTrue((ROOT.parents[2] / "amd" / "samples" / SAMPLE / "main.go").is_file())
        reference = read_reference(reference_paths("v1.2"))
        seen, order = [], []
        for batch in matrix_batches(matrix_jobs(reference, None)):
            for job in batch["jobs"]:
                if job["sample"] != SAMPLE:
                    continue
                ids = [int(i) for i in job["series"].split()]
                self.assertEqual(ids, sorted(ids))
                for series_id in ids:
                    series = reference["series"][series_id]
                    params = series["parameters"]
                    self.assertEqual((series["axis"], len(series["cases"])), ("passes", 3))
                    self.assertNotIn("dedicated_job", series)
                    order.append((series_id, tuple(params.values())))
                    for case in series["cases"]:
                        key = (*params.values(), case["x"])
                        operation, policy, burst, groups, mib, passes = key
                        seen.append(key)
                        times = case["measured_ns"]
                        self.assertEqual(len(times), 7)
                        self.assertTrue(all(type(t) is int and t > 0 for t in times))
                        self.assertEqual(case["launches"], [[symbol(operation, burst, policy), groups * GROUP_SIZE,
                                                             1, 1, GROUP_SIZE, 1, 1, median(times)]])
                        self.assertEqual(case["args"], [
                            f"-operation={operation}", f"-cache-policy={policy}", f"-burst={burst}",
                            f"-workgroups={groups}", f"-working-set-mib={mib}", f"-passes={passes}"])
        self.assertCountEqual(seen, list(configurations()))
        self.assertEqual([key for _, key in sorted(order)], list(series_order()))


if __name__ == "__main__":
    unittest.main()
