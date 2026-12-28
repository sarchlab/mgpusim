import csv
import gzip
import hashlib
import io
import json
import math
import os
import tempfile
import unittest
from argparse import Namespace
from collections import Counter
from contextlib import redirect_stdout
from functools import partial
from itertools import product
from pathlib import Path
from unittest.mock import call, patch

import psycopg
import psycopg.errors

import report_db
import strided_dispatches
from build_strided_access_reference import READS, build
from workflow import (
    BASELINE_SOURCES,
    BUDGET_SECONDS,
    BATCHES_PER_SAMPLE,
    HARDWARE_VALUE_NAME,
    LOG_TAIL_LINES,
    PROMOTE,
    MAX_JOBS,
    REFERENCES,
    SERIES_BUDGET_SKIP_REASON,
    SKIPPED_WRITE_POINTS,
    SMALL_SERIES_CASES,
    WRITE_DEADLINE_SECONDS,
    benchmark_definitions,
    case_points,
    finalize,
    matrix_jobs,
    matrix_batches,
    matrix_rows,
    plan,
    queued_progress,
    read_reference,
    reference_paths,
    report_group,
    run_key,
    run_series,
    series_ids,
    select_series,
    sweep,
)

V12_REFERENCES = reference_paths("v1.2-original")
SHAPE = [64, 64, 1, 16, 16, 1]
HARDWARE = ["kernel(float*)", *SHAPE, 2000]
SIMULATED = ["kernel", *SHAPE, 1500]
SERIES = {
    "benchmark": "example",
    "kind": "full",
    "sample": "example",
    "axis": "size",
    "parameters": {"block_size": 16},
    "cases": [{"case": i, "x": i * 64, "launches": [HARDWARE]} for i in range(1, 4)],
}
def point_for(series, launches, status="complete"):
    case = series["cases"][0]
    (point,) = case_points(series, case, {"status": status, "launches": launches})
    return point


class PointTest(unittest.TestCase):
    def test_points_match_launches_and_keep_failed_verification_timing(self):
        case = SERIES["cases"][0]
        (verified,) = case_points(SERIES, case, {"status": "complete", "launches": [SIMULATED]})
        self.assertEqual(verified["values"], {"mi300x": 2000, "mgpusim": 1500})
        self.assertEqual(verified["non_scaling_params"], {"block_size": 16})
        self.assertEqual(verified["launch"], {"kernel": "kernel", "index": 1})
        self.assertNotIn("statuses", verified)

        (failed,) = case_points(SERIES, case, {
            "status": "verification_failed", "reason": "Mismatch", "launches": [SIMULATED],
        })
        self.assertEqual(failed["values"]["mgpusim"], 1500)
        self.assertEqual(failed["statuses"]["mgpusim"]["state"], "verification_failed")

        unmatched = point_for(SERIES, [["other_kernel", *SHAPE, 1500]])
        self.assertIsNone(unmatched["values"]["mgpusim"])
        self.assertEqual(unmatched["statuses"]["mgpusim"]["state"], "unsupported")
        self.assertNotIn("symbol", unmatched["statuses"]["mgpusim"])

    def test_only_tier_one_points_are_micro(self):
        for kind in ("micro", "full", "library", "dsl"):
            row = {**SERIES, "kind": kind}
            expected = "micro" if kind == "micro" else "full"
            self.assertEqual(point_for(row, [SIMULATED])["group"], expected)
            skipped = {"status": "unsupported", "reason": SERIES_BUDGET_SKIP_REASON}
            point, = case_points(row, row["cases"][0], skipped)
            self.assertEqual(point["group"], expected)
            self.assertEqual(row["kind"], kind)
        with self.assertRaisesRegex(ValueError, "example has kind 'other'"):
            point_for({**SERIES, "kind": "other"}, [SIMULATED])

    def test_case_parameters_are_added_to_those_of_the_series(self):
        cases = [
            {**case, "parameters": {"ops_per_iter": ops}}
            for case, ops in zip(SERIES["cases"], (2, 4, 4))
        ]
        series = {**SERIES, "cases": cases}
        point = point_for(series, [SIMULATED])
        self.assertEqual(
            point["non_scaling_params"],
            {"block_size": 16, "ops_per_iter": 2},
        )
        params = benchmark_definitions([series])["example"]["params"]
        self.assertEqual(list(params), ["size", "block_size", "ops_per_iter"])

    def test_missing_parameters_are_distinct_from_explicit_values(self):
        case = SERIES["cases"][0]
        other = {**case, "parameters": {"count": 0, "enabled": False}}
        result = {"status": "complete", "launches": [SIMULATED]}
        names = ["block_size", "count", "enabled"]
        (missing,) = case_points(SERIES, case, result, non_scaling=names)
        (explicit,) = case_points(SERIES, other, result, non_scaling=names)
        self.assertEqual(missing["non_scaling_params"], {
            "block_size": 16, "count": "(unspecified)", "enabled": "(unspecified)",
        })
        self.assertEqual(explicit["non_scaling_params"], {"block_size": 16, "count": 0, "enabled": False})
        reserved = {"count": "(unspecified)"}
        for row in ({**SERIES, "parameters": reserved}, {**SERIES, "cases": [{**case, "parameters": reserved}]}):
            with self.assertRaisesRegex(ValueError, "reserved"):
                benchmark_definitions([row])

    def test_long_reasons_are_bounded_without_splitting_characters(self):
        reason = "panic: " + "é" * 600  # 1,207 UTF-8 bytes
        result = {"status": "failed", "reason": reason}
        (point,) = case_points(SERIES, SERIES["cases"][0], result)
        sent = point["statuses"]["mgpusim"]["reason"]
        self.assertLessEqual(len(sent.encode()), 1000)
        self.assertTrue(sent.endswith("…"))
        self.assertTrue(reason.startswith(sent[:-1]))
        self.assertEqual(result["reason"], reason)
        short = {"status": "failed", "reason": "é" * 500}  # exactly 1,000 bytes
        (point,) = case_points(SERIES, SERIES["cases"][0], short)
        self.assertEqual(point["statuses"]["mgpusim"]["reason"], short["reason"])

    def test_unsuccessful_cases_keep_their_status(self):
        case = SERIES["cases"][0]
        (timeout,) = case_points(SERIES, case, {"status": "timeout", "reason": "Budget expired."})
        self.assertIsNone(timeout["values"]["mgpusim"])
        self.assertEqual(timeout["values"]["mi300x"], 2000)
        self.assertEqual(
            timeout["statuses"]["mgpusim"], {"state": "timeout", "reason": "Budget expired."}
        )
        (skipped,) = case_points(
            SERIES, case, {"status": "unsupported", "reason": SERIES_BUDGET_SKIP_REASON}
        )
        self.assertEqual(skipped["statuses"]["mgpusim"]["symbol"], "↷")

    def test_lbm_exported_kernel_matches_only_with_matching_geometry(self):
        hardware = [
            "lbm::lbm_collide_stream_kernel(float const*, float*, lbm::Layout)",
            *SHAPE,
            2000,
        ]
        simulated = ["lbm_collide_stream_kernel", *SHAPE, 1500]
        different_geometry = ["lbm_collide_stream_kernel", 32, *SHAPE[1:], 1500]
        for benchmark, launch, expected in (
            ("parboil_lbm", simulated, 1500),
            ("parboil_lbm", different_geometry, None),
            ("example", simulated, None),
        ):
            with self.subTest(benchmark=benchmark, launch=launch):
                series = {
                    **SERIES,
                    "benchmark": benchmark,
                    "cases": [{"case": 1, "x": 64, "launches": [hardware]}],
                }
                self.assertEqual(point_for(series, [launch])["values"]["mgpusim"], expected)

    def test_only_the_cache_latency_primer_is_omitted(self):
        geometry = [1, 1, 1, 1, 1, 1]
        hardware = ["pointer_chase_kernel(unsigned int const*)", *geometry, 2000]
        primer = ["pointer_chase_kernel", *geometry, 100]
        measured = ["pointer_chase_kernel", *geometry, 1500]
        different_geometry = ["pointer_chase_kernel", 2, *geometry[1:], 100]
        other_kernel = ["other_kernel", *geometry, 100]
        for benchmark, launches, expected in (
            ("pointer_chasing_scalar", [primer, measured], 1500),
            ("pointer_chasing_scalar", [measured], 1500),
            ("pointer_chasing_scalar", [primer, primer, measured], None),
            ("pointer_chasing_scalar", [different_geometry, measured], None),
            ("pointer_chasing_scalar", [primer, different_geometry], None),
            ("pointer_chasing_scalar", [other_kernel, measured], None),
            ("pointer_chasing_scalar", [primer, other_kernel], None),
            ("example", [primer, measured], None),
        ):
            with self.subTest(benchmark=benchmark, launches=launches):
                series = {
                    **SERIES,
                    "benchmark": benchmark,
                    "cases": [{"case": 1, "x": 64, "launches": [hardware]}],
                }
                point = point_for(series, launches)
                self.assertEqual(point["values"]["mgpusim"], expected)
                if expected is None:
                    self.assertEqual(point["statuses"]["mgpusim"]["state"], "unsupported")
                else:
                    self.assertNotIn("statuses", point)


    def test_vector_chase_pairs_the_second_dispatch_for_each_lane_count(self):
        name = "vector_pointer_chase_kernel"
        for lanes in (1, 64):
            geometry = [lanes, 1, 1, lanes, 1, 1]
            hardware = [name, *geometry, 2000]
            primer = [name, *geometry, 100]
            measured = [name, *geometry, 1500]
            wrong_size = [name, 65 - lanes, *geometry[1:], 1500]
            scalar = ["pointer_chase_kernel", *geometry, 1500]
            for real, simulated, expected in (
                (hardware, [primer, measured], 1500),
                (hardware, [primer], None),
                (hardware, [primer, measured, measured], None),
                (hardware, [wrong_size, measured], None),
                (hardware, [primer, wrong_size], None),
                (hardware, [scalar, measured], None),
                (hardware, [primer, scalar], None),
                (scalar, [scalar, scalar], None),
            ):
                with self.subTest(lanes=lanes, real=real, simulated=simulated):
                    series = {**SERIES, "benchmark": "pointer_chasing_vector",
                              "cases": [{"case": 1, "x": 64, "launches": [real]}]}
                    self.assertEqual(point_for(series, simulated)["values"]["mgpusim"], expected)


class LaunchTest(unittest.TestCase):
    def test_each_dispatch_is_the_kth_call_of_its_kernel(self):
        kernels = ("lbm::collide", "copy", "lbm::collide", "lbm::collide", "copy")
        hardware = [[f"{name}(int)", *SHAPE, 2000 + i] for i, name in enumerate(kernels)]
        simulated = [[name, *SHAPE, 1500 + i] for i, name in enumerate(kernels)]
        cases = [{"case": c, "x": c * 64, "launches": hardware} for c in (1, 2)]
        series = {**SERIES, "cases": cases}
        expected = [("lbm::collide", 1), ("copy", 1), ("lbm::collide", 2), ("lbm::collide", 3),
                    ("copy", 2)]
        for case, result in (
            (cases[0], {"status": "complete", "launches": simulated}),
            # The counter restarts in every case, whatever the simulation did.
            (cases[1], {"status": "timeout", "reason": "Budget expired."}),
        ):
            with self.subTest(case=case["case"]):
                points = case_points(series, case, result)
                self.assertEqual(
                    [(p["launch"]["kernel"], p["launch"]["index"]) for p in points], expected
                )
                for point in points:
                    self.assertEqual(point["non_scaling_params"], {"block_size": 16})
                self.assertEqual(
                    [p["values"]["mi300x"] for p in points], [row[-1] for row in hardware]
                )
        points = case_points(series, cases[0], {"status": "complete", "launches": simulated})
        self.assertEqual([p["values"]["mgpusim"] for p in points], [row[-1] for row in simulated])
        self.assertFalse(any("statuses" in p for p in points))

    def test_launch_is_not_a_declared_parameter(self):
        definition = benchmark_definitions([SERIES])["example"]
        self.assertNotIn("launch", definition["params"])
        self.assertNotIn("launch_group", definition["params"])
        point = point_for(SERIES, [SIMULATED])
        self.assertEqual(set(point["non_scaling_params"]), set(definition["params"]) - {"size"})


class PromoteTest(unittest.TestCase):
    def test_promote_is_declared_only_for_a_declared_non_scaling_param(self):
        self.assertEqual(PROMOTE, {
            "strided_read": "lane_stride_bytes",
            "strided_write": "lane_stride_bytes",
            "grouped_memory_access": "ops_per_group",
            "sustained_memory": "burst",
            "loop_wait_layout": "loop_head_offset",
            "code_fetch_latency": "loops",
        })
        declared = {**SERIES, "benchmark": "grouped_memory_access", "parameters": {"ops_per_group": 2}}
        varied = {**SERIES, "benchmark": "sustained_memory", "parameters": {},
                  "cases": [{**case, "parameters": {"burst": 4}} for case in SERIES["cases"]]}
        missing = {**SERIES, "benchmark": "strided_read"}
        scaling = {**SERIES, "benchmark": "code_fetch_latency", "axis": "loops"}
        definitions = benchmark_definitions([declared, varied, missing, scaling, SERIES])
        self.assertEqual(definitions["grouped_memory_access"]["promote"], "ops_per_group")
        self.assertEqual(definitions["sustained_memory"]["promote"], "burst")
        for bench in ("strided_read", "code_fetch_latency", "example"):
            with self.subTest(benchmark=bench):
                self.assertNotIn("promote", definitions[bench])

    def test_mi300x_reference_chart_defaults(self):
        definitions = benchmark_definitions(read_reference(REFERENCES)["series"])
        promoted = {b: d["promote"] for b, d in definitions.items() if "promote" in d}
        self.assertEqual(promoted, {
            **{b: p for b, p in PROMOTE.items() if b != "loop_wait_layout"},
            "fp16_throughput": "threads_per_block",
            "fp32_throughput": "threads_per_block",
            "fp64_throughput": "threads_per_block",
            "int32_throughput": "threads_per_block",
            "memory_level_bandwidth": "workgroups",
            "mfma_issue": "num_waves",
            "wide_memory": "num_waves",
            "shared_mem_bandwidth": "block_size",
            "mixbench": "flops_per_byte",
            "instruction_cost": "ops_per_iter",
            "instruction_sequence": "instruction_gap",
            "loop_wait": "layout",
        })
        for bench, param in promoted.items():
            self.assertIn(param, definitions[bench]["params"])
            self.assertNotEqual(param, definitions[bench]["scaling_param"])
        defaults = {b: d["divide_by_x"] for b, d in definitions.items() if "divide_by_x" in d}
        self.assertEqual(defaults, {
            "sequential_memory_scan": True, "memory_bandwidth": True, "instruction_pointer_chase": True,
        })
        levels = {b: d["display_level"] for b, d in definitions.items() if "display_level" in d}
        self.assertEqual(levels, dict.fromkeys((
            "instruction_cost", "instruction_sequence", "loop_wait", "code_fetch_latency",
            "grouped_memory_access", "sustained_memory", "instruction_pointer_chase",
        ), "program"))
        breaks = {b: d["promote_breaks"] for b, d in definitions.items() if "promote_breaks" in d}
        self.assertEqual(breaks, {"strided_read": [256, 32768], "strided_write": [256, 32768]})

    def test_level_and_breaks_require_the_matching_promotion(self):
        for bench, axis in (("code_fetch_latency", "loops"), ("strided_write", "lane_stride_bytes")):
            row = {**SERIES, "kind": "micro", "benchmark": bench}
            for changed in (row, {**row, "axis": axis}):
                definition = benchmark_definitions([changed])[bench]
                self.assertNotIn("promote", definition)
                self.assertNotIn("display_level", definition)
                self.assertNotIn("promote_breaks", definition)
            with patch.dict(PROMOTE, {bench: "block_size"}):
                definition = benchmark_definitions([row])[bench]
                self.assertEqual(definition["promote"], "block_size")
                self.assertNotIn("display_level", definition)
                self.assertNotIn("promote_breaks", definition)

    def test_mi300x_micro_overrides_do_not_change_other_reports(self):
        rows = [
            {**SERIES, "benchmark": "mfma_issue", "parameters": {"num_waves": 2}},
            {**SERIES, "benchmark": "loop_wait_layout", "parameters": {"loop_head_offset": 4}},
            {**SERIES, "benchmark": "instruction_cost", "parameters": {"ops_per_iter": 2}},
            {**SERIES, "benchmark": "strided_read", "parameters": {"lane_stride_bytes": 4}},
            {**SERIES, "benchmark": "code_fetch_latency", "parameters": {"loops": 2}},
        ]
        for device, kind in (("mi355x", "micro"), ("mi300x", "full"), ("mi300x", "library"), ("mi300x", "dsl")):
            with self.subTest(device=device, kind=kind):
                definitions = benchmark_definitions(dict(row, device=device, kind=kind) for row in rows)
                self.assertNotIn("promote", definitions["mfma_issue"])
                self.assertEqual(definitions["loop_wait_layout"]["promote"], "loop_head_offset")
                self.assertNotIn("promote", definitions["instruction_cost"])
                self.assertNotIn("promote_breaks", definitions["strided_read"])
                self.assertNotIn("display_level", definitions["code_fetch_latency"])


class DivideByXTest(unittest.TestCase):
    def test_default_requires_the_matching_device_kind_axis_and_no_promotion(self):
        for name, axis in (("sequential_memory_scan", "array_bytes"), ("memory_bandwidth", "buffer_size_mb"),
                           ("instruction_pointer_chase", "target_blocks")):
            row = {**SERIES, "benchmark": name, "kind": "micro", "device": "mi300x", "axis": axis}
            self.assertIs(benchmark_definitions([row])[name]["divide_by_x"], True)
            for change in ({"device": "mi355x"}, {"kind": "full"}, {"axis": "size"}):
                with self.subTest(benchmark=name, change=change):
                    definition = benchmark_definitions([{**row, **change}])[name]
                    self.assertNotIn("divide_by_x", definition)
                    self.assertNotIn("display_level", definition)
            with patch.dict(PROMOTE, {name: "block_size"}):
                definition = benchmark_definitions([row])[name]
                self.assertEqual(definition["promote"], "block_size")
                self.assertNotIn("divide_by_x", definition)
                self.assertNotIn("display_level", definition)


class ReferenceTest(unittest.TestCase):
    def test_series_of_several_references_are_concatenated_in_order(self):
        first = {**SERIES, "benchmark": "first"}
        second = {**SERIES, "benchmark": "second", "hardware": "Other machine (median)"}
        with tempfile.TemporaryDirectory() as folder:
            paths = []
            for name, series in (("a", [first, first]), ("b", [second])):
                paths.append(Path(folder) / f"{name}.json.gz")
                with gzip.open(paths[-1], "wt") as file:
                    json.dump({"benchmark_revision": name, "series": series}, file)
            reference = read_reference(paths)
        self.assertEqual(
            [(row["id"], row["benchmark"]) for row in matrix_rows(reference, "")],
            [(0, "first"), (1, "first"), (2, "second")],
        )
        self.assertEqual(matrix_rows(reference, "second"), [
            {"id": 2, "benchmark": "second", "sample": "example"},
        ])
        definitions = benchmark_definitions(reference["series"])
        hardware = {
            name: {key: value["name"] for key, value in row["values"].items()
                   if value["role"] == "hardware_measurement"}
            for name, row in definitions.items()
        }
        self.assertEqual(hardware, {
            "first": {"mi300x": HARDWARE_VALUE_NAME},
            "second": {"mi300x": HARDWARE_VALUE_NAME},
        })
        point = point_for(second, [SIMULATED])
        self.assertEqual(point["values"], {"mi300x": 2000, "mgpusim": 1500})

    def test_mixed_origins_share_one_baseline_within_a_benchmark(self):
        legacy = {**SERIES, "hardware": "MI300X VF kernel time (median, supplementary collection)"}
        definition = benchmark_definitions([SERIES, legacy])["example"]
        self.assertEqual(definition["values"]["mi300x"]["name"], HARDWARE_VALUE_NAME)
        for source in (legacy, SERIES):
            self.assertEqual(point_for(source, [SIMULATED])["values"], {"mi300x": 2000, "mgpusim": 1500})

    def test_a_series_needs_a_known_kind_shared_by_its_benchmark(self):
        unset = {key: value for key, value in SERIES.items() if key != "kind"}
        micro = {**SERIES, "kind": "micro"}
        for rows, message in (
            ([SERIES, unset], "example has kind None"),
            ([{**SERIES, "kind": "mi300x"}], "example has kind 'mi300x'"),
            ([SERIES, micro], "example mixes kinds"),
        ):
            with self.subTest(message), tempfile.TemporaryDirectory() as folder:
                # Across files, too.
                paths = [Path(folder) / f"{i}.json.gz" for i in range(len(rows))]
                for path, row in zip(paths, rows):
                    with gzip.open(path, "wt") as file:
                        json.dump({"series": [row]}, file)
                with self.assertRaisesRegex(ValueError, message):
                    read_reference(paths)

    def test_historical_names_select_the_same_jobs_as_renamed_samples(self):
        reference = read_reference(V12_REFERENCES)
        for old, new in (
            ("strided_access", "strided_read"),
            ("strided_store", "strided_write"),
            ("cache_latency", "pointer_chasing_scalar"),
            ("cache_latency_vector", "pointer_chasing_vector"),
            ("vmem_group", "grouped_memory_access"),
        ):
            with self.subTest(benchmark=new):
                jobs = matrix_rows(reference, new)
                self.assertEqual(jobs, matrix_rows(reference, old))
                self.assertTrue(all(row["sample"] == new for row in jobs))
                self.assertTrue((Path(__file__).resolve().parents[3] / "amd/samples" /
                                 new / "main.go").is_file())

    def test_checked_in_references_have_the_expected_kinds(self):
        benchmarks, series, points = {}, Counter(), Counter()
        for row in read_reference(V12_REFERENCES)["series"]:
            benchmarks.setdefault(row["kind"], set()).add(row["benchmark"])
            series[row["kind"]] += 1
            points[row["kind"]] += sum(len(case["launches"]) for case in row["cases"])
        self.assertEqual(benchmarks["micro"], {
            "pointer_chasing_scalar", "pointer_chasing_vector", "code_fetch_latency", "empty_kernel", "fp16_throughput",
            "fp32_throughput", "fp64_throughput", "global_memory_concurrency", "instruction_cost", "int32_throughput",
            "loop_wait", "loop_wait_layout", "memory_bandwidth", "mixbench", "shared_mem_bandwidth", "strided_read", "strided_write", "grouped_memory_access",
            "cu_loop", "cu_grid", "cu_vmem",
        })
        self.assertEqual(len(benchmarks["full"]), 34)
        self.assertEqual(series, {"micro": 10887, "full": 110})
        self.assertEqual(points, {"micro": 46003, "full": 454469})

    def test_default_report_covers_all_five_tiers_in_two_groups(self):
        rows = read_reference(REFERENCES)["series"]
        self.assertEqual(Counter(row["kind"] for row in rows),
                         {"micro": 10026, "full": 206, "library": 121, "dsl": 216})
        for group, expected in (("micro", (41, 10026, 41972, 81955)), ("full", (62, 543, 7195, 868716))):
            selected = [row for row in rows if report_group(row) == group]
            benchmarks = {row["benchmark"] for row in selected}
            cases = [case for row in selected for case in row["cases"]]
            launches = sum(len(case["launches"]) for case in cases)
            self.assertEqual((len(benchmarks), len(selected), len(cases), launches), expected)

    def test_checked_in_references_declare_consistent_hardware_series(self):
        definitions = benchmark_definitions(read_reference(REFERENCES)["series"])
        names = {}
        for row in definitions.values():
            for key, value in row["values"].items():
                names.setdefault(key, set()).add(value["name"])
        self.assertEqual(names, {
            "mi300x": {"MI300X wave-clock span (median)"},
            "mgpusim": {"MGPUSim wave-clock span"},
        })

    def test_new_baseline_can_replace_one_measurement_and_reuse_sources(self):
        # Change one code-fetch case in a temporary successor to the v1.2 baseline.
        with tempfile.TemporaryDirectory() as folder:
            updated_path = Path(folder) / "code-fetch-v1.3.json.gz"
            with gzip.open(V12_REFERENCES[1], "rt") as stream:
                collection = json.load(stream)
            launch = collection["series"][0]["cases"][0]["launches"][0]
            original_duration = launch[-1]
            launch[-1] += 1
            with gzip.open(updated_path, "wt") as stream:
                json.dump(collection, stream)

            sources = list(BASELINE_SOURCES["v1.2-original"])
            sources[1] = updated_path
            with patch.dict(BASELINE_SOURCES, {"v1.3": sources}):
                selected = reference_paths("v1.3")
                self.assertEqual(reference_paths("v1.2-original"), V12_REFERENCES)
                self.assertEqual(selected, [V12_REFERENCES[0], updated_path, *V12_REFERENCES[2:]])
                revised = read_reference(selected[1:2])
        changed = revised["series"][0]["cases"][0]["launches"][0]
        self.assertEqual(changed[-1], original_duration + 1)
        changed[-1] = original_duration
        self.assertEqual(revised, read_reference(V12_REFERENCES[1:2]))

    def test_checked_in_references_keep_the_v12_series_first(self):
        self.assertEqual(
            [path.name for path in V12_REFERENCES],
            ["mi300x-v1.2.json.gz", "mi300x-code-fetch-latency.json.gz",
             "mi300x-loop-kernels.json.gz", "mi300x-strided-access.json.gz", "mi300x-vector-pointer-chase.json.gz",
             "mi300x-vector-memory.json.gz", "mi300x-global-memory-concurrency.json.gz", "mi300x-cu-issue.json.gz",
             "mi300x-loop-wait-layout.json.gz", "mi300x-empty-kernel.json.gz"],
        )
        with gzip.open(V12_REFERENCES[0], "rt") as file:
            main = json.load(file)
        self.assertEqual(main["benchmark_revision"], "7f2c5552a43b16ad95b90fed88e61f0c80c5236b")
        self.assertEqual(main["core_clock_limit_mhz"], 1680)
        self.assertEqual(main["timer"], "rocprofv3")
        v12 = main["series"]
        self.assertEqual(sum(len(row["cases"]) for row in v12), 2861)
        series = read_reference(V12_REFERENCES)["series"]
        v12 = [dict(row, benchmark="pointer_chasing_scalar", sample="pointer_chasing_scalar")
               if row["benchmark"] == "cache_latency" else row for row in v12]
        self.assertEqual(series[: len(v12)], v12)
        fetch = read_reference(V12_REFERENCES[1:2])["series"]
        self.assertEqual(series[len(v12): len(v12) + len(fetch)], fetch)
        loops = read_reference(V12_REFERENCES[2:3])["series"]
        byte_load = read_reference(V12_REFERENCES[3:4])["series"]
        vector = read_reference(V12_REFERENCES[4:6])["series"]
        concurrency = read_reference(V12_REFERENCES[6:7])["series"]
        cu_issue = read_reference(V12_REFERENCES[7:8])["series"]
        layout = read_reference(V12_REFERENCES[8:9])["series"]
        empty = read_reference(V12_REFERENCES[9:10])["series"]
        self.assertEqual(series, v12 + fetch + loops + byte_load + vector + concurrency + cu_issue + layout + empty)
        self.assertEqual(
            {row["benchmark"] for row in loops}, {"instruction_cost", "loop_wait"}
        )
        self.assertFalse(
            {"code_fetch_latency", "instruction_cost", "loop_wait"}
            & {row["benchmark"] for row in v12}
        )
        # Two iteration counts of each of the 782 loop-kernel configurations.
        self.assertEqual(sum(len(row["cases"]) for row in loops), 1564)
        self.assertEqual({case["x"] for row in loops for case in row["cases"]}, {4096, 16384})
        for row in loops:
            for case in row["cases"]:
                ((name, *shape, nanoseconds),) = case["launches"]
                self.assertTrue(name.startswith(("ic_", "lw_")))
                threads = row["parameters"]["threads_per_block"]
                self.assertEqual(shape, [threads, 1, 1, threads, 1, 1])
                self.assertGreater(nanoseconds, 0)
                self.assertIn(f"-iterations={case['x']}", case["args"])
                self.assertEqual(set(case["parameters"]), {"ops_per_iter"} | (
                    {"dependency"} if row["benchmark"] == "instruction_cost" else {"layout"}
                ))
        self.assertEqual([row["parameters"]["loops"] for row in fetch], [1, 4, 8, 16])
        for row in fetch:
            sizes = [2**k for k in range(4, 17)]
            self.assertEqual([case["x"] for case in row["cases"]], sizes)
            for case in row["cases"]:
                ((name, *shape, nanoseconds),) = case["launches"]
                self.assertEqual(name.split("(")[0], f"fetch_kernel_{case['x']}")
                self.assertEqual(shape, [64, 1, 1, 64, 1, 1])
                self.assertGreater(nanoseconds, 0)
                loops = row["parameters"]["loops"]
                self.assertEqual(case["args"], [f"-body-ops={case['x']}", f"-loops={loops}"])
        cases = [case["case"] for row in series for case in row["cases"]]
        self.assertEqual(len(cases), len(set(cases)))
        self.assertTrue(all(len(batch["jobs"]) <= MAX_JOBS
                            for batch in matrix_batches(matrix_jobs({"series": series}, ""))))

    def test_empty_kernel_sweep_has_one_ci_job_per_block_size(self):
        reference = read_reference(V12_REFERENCES)
        jobs = matrix_jobs(reference, "empty_kernel")
        rows = [reference["series"][int(job["series"])] for job in jobs]
        self.assertCountEqual([row["parameters"]["block_size"] for row in rows],
                              [32, *range(64, 1025, 64)])
        grids = [1, 8, 64, 512, 4096, 32768, 100000, 262144, 500000, 1000000, 2097152]
        for row in rows:
            size = row["parameters"]["block_size"]
            self.assertEqual([c["x"] for c in row["cases"]], grids)
            for case in row["cases"]:
                n = case["x"]
                self.assertEqual(case["args"], [f"-num-blocks={n}", f"-block-size={size}"])
                ((name, *shape, ns),) = case["launches"]
                self.assertEqual((name, shape), ("empty_kernel()", [n * size, 1, 1, size, 1, 1]))
                self.assertEqual(case["repetitions"], 7)
                self.assertGreater(ns, 0)
                if "measured_ns" in case:
                    self.assertEqual(len(case["measured_ns"]), 7)
                    self.assertEqual(ns, sorted(case["measured_ns"])[3])

    def test_strided_reference_reproduces_every_measured_cell(self):
        path = V12_REFERENCES[3]
        with gzip.open(path, "rt") as f:
            data = json.load(f)
        self.assertEqual(list(data["sources"]), ["global", "buffer"])
        all_series = []
        for mode, repetitions, count in (("global", 3, 700), ("buffer", 7, 2800)):
            record = data["sources"][mode]["timings"]
            raw = path.with_name(record["name"]).read_bytes()
            self.assertEqual(hashlib.sha256(raw).hexdigest(), record["sha256"])
            rows = list(csv.DictReader(raw.decode().splitlines()))
            measured = build(rows, mode)
            self.assertEqual(len(measured), count)
            self.assertTrue(all([case["x"] for case in series["cases"]] == list(READS)
                                for series in measured))
            self.assertTrue(all(case["repetitions"] == repetitions
                                for series in measured for case in series["cases"]))
            with self.assertRaisesRegex(ValueError, "Missing measured cell"):
                build(rows[:-1], mode)
            all_series.extend(measured)
        self.assertEqual(all_series, data["series"])

    def test_vector_chase_reference_pairs_each_measured_dispatch(self):
        with gzip.open(V12_REFERENCES[4], "rt") as f:
            capture = json.load(f)
        self.assertEqual(capture["archive_sha256"], "1dc1e4bb3d66063c8582d0ee3e6a533cebaa14e32636bb3adf65ef17bd35e0cc")
        self.assertEqual([s["parameters"]["active_lanes"] for s in capture["series"]], [1, 64])
        for series in capture["series"]:
            lanes = series["parameters"]["active_lanes"]
            sizes = [case["x"] for case in series["cases"]]
            self.assertEqual(len(set(sizes)), 26)
            self.assertEqual((min(sizes), max(sizes)), (4096, 4 << 30))
            for case in series["cases"]:
                self.assertEqual(len(case["measured_ns"]), 7)
                median = sorted(case["measured_ns"])[3]
                (launch,) = case["launches"]
                self.assertEqual(launch, ["vector_pointer_chase_kernel", lanes, 1, 1, lanes, 1, 1, median])
                self.assertIn(f"-active-lanes={lanes}", case["args"])
                self.assertIn(f"-array-bytes={case['x']}", case["args"])

    def test_individual_dispatches_reproduce_measured_medians(self):
        folder = V12_REFERENCES[3].parent
        for mode, count in (("global", 8400), ("buffer", 78400)):
            dispatches = folder / f"mi300x-strided-access-{mode}-dispatches.csv.gz"
            cases = strided_dispatches.read_dispatches(mode, dispatches)
            self.assertEqual(sum(len(samples) for samples in cases.values()), count)
            result = io.StringIO(newline="")
            strided_dispatches.summarize(mode, cases, result)
            self.assertEqual(result.getvalue().encode(), (folder / f"mi300x-strided-access-{mode}.csv").read_bytes())

    def test_v12_preserves_every_series_case_and_measurement(self):
        # From the ordered measurements preceding the label unification (4bbe2b9)
        # and the kinds, which are not measurements.
        digest = hashlib.sha256()
        for path in V12_REFERENCES[:4]:
            with gzip.open(path, "rt") as stream:
                for series in json.load(stream)["series"]:
                    series.pop("kind", None)
                    digest.update(json.dumps(series, sort_keys=True, separators=(",", ":")).encode() + b"\n")
        self.assertEqual(digest.hexdigest(), "9c84ab08c97ef2ef3a647d7e27f6c6a734d3fbf0b24a50c50e806c28e4229bc3")

    def test_vector_memory_reference_covers_native_grid(self):
        with gzip.open(V12_REFERENCES[5], "rt") as file:
            series = json.load(file)["series"]
        lines, groups, stores = set(), set(), set()
        for row in series:
            p = row["parameters"]
            grouped = row["sample"] == "vmem_group"
            self.assertEqual([c["x"] for c in row["cases"]],
                             [64, 128, 256, 512] if grouped else [1, 8, 64, 512])
            for c in row["cases"]:
                self.assertGreater(c["launches"][0][-1], 0)
                self.assertEqual(c["repetitions"], 7)
            if grouped:
                groups.add((p["operation"], p["ops_per_group"], p["instruction_stride_bytes"],
                            p["group_stride_bytes"]))
            elif p["sweep"] == "cache_lines":
                lines.add((row["sample"], p["cache_policy"], p["num_waves"], p["lane_stride_bytes"]))
            else:
                stores.add((p["wave_layout"], p["cache_policy"], p["num_waves"], p["lane_stride_bytes"]))
        waves, policies = [1, 2, 4, 8, 16], ["T", "NT"]
        self.assertEqual(lines, set(product(["strided_access", "strided_store"], policies, waves,
                                            range(128, 256 * 128 + 1, 128))))
        self.assertEqual(groups, set(product(["load", "store"], [*range(1, 17), 32, 64],
                                             [0, 4, 8, 16, 128], [0, 8192])))
        native = [*range(0, 257, 4), 1024, 2048, 4096, 16384, 524288]
        self.assertEqual(stores, set(product(["shared", "private"], policies, waves, native)))

    def test_global_memory_concurrency_reference_matches_dispatch_geometry(self):
        with gzip.open(V12_REFERENCES[6], "rt") as file:
            series = json.load(file)["series"]
        self.assertEqual(len(series), 16)
        sample = "global_memory_concurrency"
        definition = benchmark_definitions(series)[sample]
        self.assertEqual(definition["scaling_param"], "payload_bytes")
        self.assertEqual(definition["params"]["payload_bytes"]["unit"], "B")
        sizes = sorted({*(2**n for n in range(16, 25)), 1500160, 3000320,
                        *(mib << 20 for mib in range(24, 129, 8))})
        combinations = set()
        for row in series:
            self.assertEqual((row["kind"], row["sample"]), ("micro", sample))
            grid, op = (row["parameters"][name] for name in ("grid", "operation"))
            combinations.add((grid, op))
            self.assertEqual([case["x"] for case in row["cases"]], sizes)
            for case in row["cases"]:
                size = case["x"]
                pitch = (size // 4 + 319) // 320 * 64
                groups = (pitch + 255) // 256 if grid == "cfd5" else int(grid.removeprefix("fixed"))
                self.assertEqual(case["args"], [f"-operation={op}", f"-grid={grid}", f"-payload-bytes={size}"])
                self.assertEqual(case["repetitions"], 7)
                ((name, *shape, median),) = case["launches"]
                self.assertEqual(name, f"global_memory_{op}")
                self.assertEqual(shape, [groups * 256, 1, 1, 256, 1, 1])
                self.assertGreater(median, 0)
        self.assertEqual(combinations, set(product(["fixed8", "fixed64", "fixed256", "cfd5"],
                                                   ["read", "write", "control_read", "control_write"])))

    def test_loop_wait_layout_has_the_matched_hardware_and_simulation_schedule(self):
        rows = read_reference(V12_REFERENCES)["series"]
        wanted = set(product(range(0, 257, 4), (64, 1024), (64, 128, 256, 512)))
        observed = []
        for row in rows:
            if row["benchmark"] != "loop_wait_layout":
                continue
            p = row["parameters"]
            offset, threads = p["loop_head_offset"], p["threads_per_block"]
            self.assertEqual(row["sample"], "loop_wait")
            self.assertEqual(row["axis"], "iterations")
            layout = f"entry_offset_{offset}"
            symbol = f"lw_{layout}_v_add_u32_k2"
            for case in row["cases"]:
                x = case["x"]
                observed.append((offset, threads, x))
                self.assertCountEqual(case["args"], [
                    "-instruction=v_add_u32", "-num-blocks=1", "-ops-per-iter=2",
                    f"-threads-per-block={threads}", f"-iterations={x}",
                    f"-layout={layout}",
                ])
                times = case["measured_ns"]
                self.assertEqual(case["repetitions"], 7)
                self.assertEqual(len(times), 7)
                self.assertTrue(all(t > 0 for t in times))
                self.assertEqual(case["launches"], [
                    [symbol, threads, 1, 1, threads, 1, 1, sorted(times)[3]]
                ])
        self.assertCountEqual(observed, wanted)

    def test_full_plan_covers_every_case_once_across_matrices(self):
        reference = read_reference(V12_REFERENCES)
        jobs = matrix_jobs(reference, None)
        batches = matrix_batches(jobs)
        self.assertEqual(len(reference["series"]), 10997)
        self.assertGreater(len(batches), 1)
        self.assertEqual(sum(batch["parallel"] for batch in batches), 40)
        self.assertTrue(all(len(batch["jobs"]) <= MAX_JOBS for batch in batches))
        expected = Counter((i, case["case"]) for i, series in enumerate(reference["series"])
                           for case in series["cases"])
        actual = Counter()
        for batch in batches:
            for job in batch["jobs"]:
                selected = select_series(reference, series_ids(job["series"]), job.get("part", "all"))
                for i, series in selected.items():
                    self.assertTrue(series["cases"])
                    actual.update((i, case["case"]) for case in series["cases"])
        self.assertEqual(actual, expected)
        self.assertLess(len(json.dumps(batches).encode("utf-16-le")), 1024**2)
        for job in jobs:
            self.assertEqual({reference["series"][i]["sample"] for i in series_ids(job["series"])},
                             {job["sample"]})
        self.assertEqual(len({job["name"] for job in jobs}), len(jobs))
        output = json.dumps(jobs, separators=(",", ":"))
        self.assertLess(len(output.encode("utf-16-le")), 1024**2)

    def test_fast_sample_pools_long_sweeps_but_keeps_dedicated_jobs(self):
        row = {**SERIES, "sample": "instruction_cost", "cases": [None] * 20}
        reference = {"series": [row] * 17 + [{**row, "dedicated_job": True}]}
        jobs = matrix_jobs(reference, None)
        self.assertCountEqual([series_ids(job["series"]) for job in jobs],
                              [list(range(16)), [16], [17]])

    def test_large_sgemm_starts_with_a_fresh_budget(self):
        reference = read_reference(REFERENCES)
        jobs = matrix_jobs(reference, "parboil_sgemm")
        self.assertEqual([job["part"] for job in jobs], ["small", "large"])
        cases = []
        for job in jobs:
            selected = select_series(reference, series_ids(job["series"]), job["part"])
            cases.append([case["x"] for case in next(iter(selected.values()))["cases"]])
        self.assertEqual((max(cases[0]), min(cases[1])), (1280, 1536))

    def test_small_series_are_dealt_to_batches_of_their_sample(self):
        def row(sample, cases, benchmark=None):
            return {"benchmark": benchmark or sample, "sample": sample, "cases": [None] * cases}

        small = SMALL_SERIES_CASES
        jobs = matrix_jobs({"series": [
            row("a", small), row("a", small + 1), row("b", 1), row("a", 1, "other"),
        ]}, None)
        self.assertEqual([(job["name"], job["sample"], job["series"]) for job in jobs], [
            ("a (series 1)", "a", "1"),
            ("a (series 0)", "a", "0"),
            ("other (series 3)", "a", "3"),
            ("b (series 2)", "b", "2"),
        ])
        # Batches of one sample may hold several benchmarks.
        n = BATCHES_PER_SAMPLE
        jobs = matrix_jobs({"series": [row("a", 1)] * n + [row("a", 1, "other")] * 2}, None)
        self.assertEqual(len(jobs), n)
        self.assertEqual(jobs[0], {"name": "a, other (2 series from 0)", "sample": "a",
                                   "series": f"0 {n}"})
        large = [row("a", small + 1)] * MAX_JOBS
        self.assertEqual(len(matrix_jobs({"series": large}, None)), MAX_JOBS)
        self.assertEqual(len(matrix_batches(matrix_jobs({"series": large + [row("b", 1)]}, None))), 2)


class RunTest(unittest.TestCase):
    def test_run_key(self):
        self.assertEqual(run_key("v4.1.0", "123"), "mgpusim-mi300x-v4.1.0")
        self.assertEqual(run_key("", "123"), "mgpusim-mi300x-preview-123")
        for tag in ("v1/2", "a b", "x" * 200):
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                run_key(tag, "123")

    def test_a_run_of_one_benchmark_declares_all_groups(self):
        micro = {**SERIES, "benchmark": "micro_example", "kind": "micro"}
        args = Namespace(benchmark="micro_example", tag="v1", run_id="1", version="v1",
                         revision="sha")
        with (
            patch.dict(os.environ, {"CALIBRATION_REPORT_DSN": "postgresql://test"}),
            patch("workflow.report_db.open_run") as open_run,
            patch("builtins.print"),
        ):
            plan({"series": [SERIES, micro]}, args)
        _, report, benchmarks, _ = open_run.call_args.args
        self.assertEqual(report["groups"], {
            "micro": {"name": "Micro benchmarks"},
            "full": {"name": "Full benchmarks", "headline": True},
        })
        self.assertEqual(list(benchmarks), ["micro_example"])

    def run_batch(self, series_list, clock, run_case, **options):
        """Run a batch; returns the x values of each write and the log."""
        writes = []

        def put_points(key, points, deadline):
            self.assertEqual((key, deadline), ("key", WRITE_DEADLINE_SECONDS))
            writes.append(points)

        log = io.StringIO()
        with (
            tempfile.TemporaryDirectory() as folder,
            patch("workflow.time.monotonic", side_effect=clock),
            patch("workflow.run_case", side_effect=run_case),
            patch("workflow.report_db.put_points", side_effect=put_points),
            redirect_stdout(log),
        ):
            output = Path(folder) / "result"
            run_series(series_list, Path("sample"), output, "key", start=0,
                       benchmarks=benchmark_definitions(series_list.values()), **options)
            self.assertEqual([p for p in output.rglob("*") if p.parent != output], [])
        return writes, log.getvalue()

    def test_a_batch_shares_one_budget_and_records_every_case(self):
        timings, directories = [], []

        def run_case(binary, case, directory, remaining):
            directory.mkdir()
            (directory / "stdout.log").write_text("output\n")
            (directory / "timing.sqlite3").touch()
            timings.append(remaining)
            directories.append(directory)
            if len(timings) < 5:
                return {"status": "complete", "launches": [SIMULATED]}
            return {"status": "timeout", "reason": "Series budget expired."}

        batch = {7: SERIES, 9: SERIES, 11: SERIES}
        writes, log = self.run_batch(
            batch, [0, 1, 2, 3, 4, *[10] * 4], run_case, budget=10)
        self.assertEqual(timings, [10, 9, 8, 7, 6])
        # Cases of the same number in different series do not collide.
        self.assertEqual([f"{d.parent.name}/{d.name}" for d in directories],
                         ["7/1", "7/2", "7/3", "9/1", "9/2"])
        # Each run case is written at once; the skipped ones share a write.
        self.assertEqual([[p["x"] for p in points] for points in writes],
                         [[64], [128], [192], [64], [128], [192, 64, 128, 192]])
        self.assertNotIn("statuses", writes[0][0])
        self.assertEqual(writes[4][0]["statuses"]["mgpusim"]["state"], "timeout")
        for point in writes[5]:
            self.assertEqual(point["statuses"]["mgpusim"], {
                "state": "unsupported", "reason": SERIES_BUDGET_SKIP_REASON, "symbol": "↷"})
        self.assertEqual(log.count("output"), 1)
        self.assertIn("series 7, x=64: complete\n", log)
        self.assertIn("series 9, x=128: timeout: Series budget expired.\noutput\n", log)
        self.assertEqual(log.count(f"unsupported: {SERIES_BUDGET_SKIP_REASON}"), 4)

    def test_skipped_cases_share_bounded_writes(self):
        launches = [HARDWARE] * (SKIPPED_WRITE_POINTS // 2)
        sizes = [1, 2, 2, 5, 1]
        series = {**SERIES, "cases": [
            {"case": i, "x": i, "launches": launches * size} for i, size in enumerate(sizes)]}
        writes, _ = self.run_batch({0: series}, [10] * 5, None, budget=10)
        half = len(launches)
        # A case is never split, even when it is larger than a write.
        self.assertEqual([len(points) for points in writes], [n * half for n in (1, 2, 2, 5, 1)])
        series = {**SERIES, "cases": SERIES["cases"] * 250}
        writes, _ = self.run_batch({0: series}, [10] * 750, None, budget=10)
        self.assertEqual([len(points) for points in writes], [500, 250])

    def test_the_log_explains_cases_that_are_not_complete(self):
        reason = "panic: " + "é" * 600

        def run_case(binary, case, directory, remaining):
            directory.mkdir()
            lines = [f"line {i}" for i in range(LOG_TAIL_LINES + 10)]
            (directory / "stdout.log").write_bytes(b"\xff" * 100_000 + "\n".join(lines).encode())
            if case["case"] == 1:
                return {"status": "failed", "reason": reason}
            return {"status": "complete", "launches": [["other", *SHAPE, 1]]}

        series = {**SERIES, "cases": SERIES["cases"][:2]}
        writes, log = self.run_batch({3: series}, [0, 0], run_case)
        self.assertLessEqual(len(writes[0][0]["statuses"]["mgpusim"]["reason"].encode()), 1000)
        head, *tail = log.splitlines()
        self.assertEqual(head, f"series 3, x=64: failed: {reason}")
        self.assertEqual(tail[:LOG_TAIL_LINES], [f"line {i}" for i in range(10, LOG_TAIL_LINES + 10)])
        self.assertEqual(
            tail[LOG_TAIL_LINES],
            "series 3, x=128: complete: "
            "Hardware and simulated kernel names, order or launch geometry differ.",
        )

    def test_a_failed_write_fails_the_job(self):
        def run_case(binary, case, directory, remaining):
            directory.mkdir()
            return {"status": "complete", "launches": [SIMULATED]}

        with (
            tempfile.TemporaryDirectory() as folder,
            patch("workflow.run_case", side_effect=run_case) as run,
            patch("workflow.report_db.put_points", side_effect=psycopg.OperationalError()),
            patch("builtins.print"),
            self.assertRaises(psycopg.OperationalError),
        ):
            run_series({0: SERIES, 1: SERIES}, Path("sample"), Path(folder), "key",
                       benchmarks=benchmark_definitions([SERIES]))
        self.assertEqual(run.call_count, 1)

    def test_single_series_upload_uses_parameters_from_other_collections(self):
        reference = read_reference(REFERENCES)
        # Sweep one series per parameter shape in isolation, including all
        # fixed-stream empty-kernel variants and all strided-read grids.
        examples = {}
        for i, series in enumerate(reference["series"]):
            if series["benchmark"] in ("empty_kernel", "strided_read"):
                examples.setdefault((series["benchmark"], frozenset(series["parameters"])), i)
        self.assertEqual(Counter(name for name, _ in examples), {"empty_kernel": 2, "strided_read": 4})
        for i in examples.values():
            series = reference["series"][i]
            fixed = series["parameters"].copy()
            with (
                self.subTest(series=i),
                tempfile.TemporaryDirectory() as folder,
                patch("workflow.report_db.open_run") as opened,
                patch("workflow.report_db.put_points") as written,
                patch("workflow.run_series", partial(run_series, budget=0)),
                redirect_stdout(io.StringIO()),
            ):
                sweep(reference, Namespace(series=[i], part="all", binary=Path("sample"), output=Path(folder),
                                           run_key="key", version="v", revision="r"))
                definition = opened.call_args.args[2][series["benchmark"]]
                names = set().union(*(fields for name, fields in examples if name == series["benchmark"]))
                self.assertEqual(set(definition["params"]), names | {series["axis"]})
                expected = {name: fixed.get(name, "(unspecified)") for name in names}
                written.assert_called_once()
                for point in written.call_args.args[1]:
                    self.assertEqual(point["non_scaling_params"], expected)
                self.assertEqual(series["parameters"], fixed)

    def test_the_series_clock_starts_before_the_run_is_opened(self):
        args = Namespace(series=[0, 1], part="all", binary=Path("sample"), output=Path("out"), run_key="key",
                         version="v", revision="r")
        with (
            patch("workflow.time.monotonic", return_value=1000),
            patch("workflow.report_db.open_run") as open_run,
            patch("workflow.run_series") as run,
        ):
            other = {**SERIES, "benchmark": "other"}
            sweep({"series": [SERIES, other, {**SERIES, "benchmark": "unused"}]}, args)
        open_run.assert_called_once()
        self.assertEqual(open_run.call_args.kwargs, {"deadline": 1000 + WRITE_DEADLINE_SECONDS})
        self.assertEqual(open_run.call_args.args[2], benchmark_definitions([SERIES, other]))
        self.assertEqual(run.call_args.args[0], {0: SERIES, 1: other})
        self.assertEqual(run.call_args.kwargs, {"start": 1000, "benchmarks": open_run.call_args.args[2]})
        self.assertLess(BUDGET_SECONDS, WRITE_DEADLINE_SECONDS)

    def test_progress_declares_the_points_the_cases_write(self):
        other = {**SERIES, "cases": [{"case": 9, "x": 64, "launches": [HARDWARE, HARDWARE]}]}
        queued = {"status": "queued", "reason": "Not run yet."}
        written = sum(len(case_points(s, c, queued)) for s in (SERIES, other) for c in s["cases"])
        self.assertEqual(written, 5)
        progress = queued_progress([SERIES, other])
        self.assertEqual((progress["total"], progress["points"]), (4, 5))

    def test_finalize_sets_the_state_and_keeps_the_declared_progress(self):
        for result, state in (("success", "completed"), ("failure", "failed"),
                              ("cancelled", "failed")):
            with (
                self.subTest(result=result),
                patch("workflow.report_db.finish_run") as finish,
                patch("builtins.print"),
            ):
                finalize({}, Namespace(run_key="key", sweep_result=result))
                finish.assert_called_once_with("key", state, None)


class Connection:
    def __init__(self, outcome, log):
        self.outcome, self.log = outcome, log

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False

    def execute(self, sql, params=None):
        if sql == report_db.STATEMENT_TIMEOUT:
            return
        self.log.append(sql)
        if self.outcome:
            raise self.outcome


class ReportDbTest(unittest.TestCase):
    def setUp(self):
        patcher = patch.dict(os.environ, {"CALIBRATION_REPORT_DSN": "postgresql://test"})
        patcher.start()
        self.addCleanup(patcher.stop)

    def attempt(self, outcomes, clock=None, deadline=math.inf, sleep=None):
        log, delays = [], []
        outcomes = iter(outcomes)

        def connect(dsn, **options):
            self.assertEqual(dsn, "postgresql://test")
            self.assertEqual(options, report_db.CONNECT_OPTIONS)
            outcome = next(outcomes)
            if isinstance(outcome, type) and outcome is psycopg.OperationalError:
                raise outcome("could not connect")
            return Connection(outcome, log)

        error = None
        try:
            report_db.call(
                "SELECT cr.put_points(%s, %s::json)", "key", [], connect=connect,
                sleep=sleep or delays.append, clock=clock or (lambda: 0), deadline=deadline,
            )
        except (psycopg.Error, TimeoutError) as caught:
            error = caught
        return error, log, delays

    def test_connection_level_errors_are_retried_with_backoff(self):
        outcomes = [psycopg.OperationalError, psycopg.errors.ConnectionFailure("broken"),
                    psycopg.errors.AdminShutdown("shutdown")] * 3 + [None]
        error, log, delays = self.attempt(outcomes)
        self.assertIsNone(error)
        self.assertEqual(len(log), 7)
        self.assertEqual(delays, [1, 2, 4, 8, 16, 32, 60, 60, 60])

    def test_validation_and_state_errors_are_final(self):
        for outcome in (
            psycopg.errors.InvalidParameterValue("points must be an array"),
            psycopg.errors.ObjectNotInPrerequisiteState("run is completed"),
            psycopg.errors.NoDataFound("run does not exist"),
        ):
            with self.subTest(outcome=type(outcome).__name__):
                error, log, delays = self.attempt([outcome, None])
                self.assertIs(error, outcome)
                self.assertEqual((len(log), delays), (1, []))

    def test_retries_stop_after_the_deadline(self):
        now = [0]

        def clock():
            return now[0]

        def connect_failures():
            while True:
                now[0] += 100
                yield psycopg.OperationalError

        error, _, delays = self.attempt(connect_failures(), clock)
        self.assertIsInstance(error, psycopg.OperationalError)
        self.assertLessEqual(len(delays) * 100, report_db.RETRY_SECONDS + 100)
        self.assertGreater(len(delays), 0)

    def test_retries_end_at_the_job_deadline(self):
        now = [0]

        def clock():
            return now[0]

        def connect_failures():
            while True:
                now[0] += 10
                yield psycopg.OperationalError

        error, _, delays = self.attempt(connect_failures(), clock, deadline=100)
        self.assertIsInstance(error, psycopg.OperationalError)
        # The seventh attempt fails at 70; a 60 s wait would pass the deadline.
        self.assertEqual(delays, [1, 2, 4, 8, 16, 32])
        self.assertEqual(now[0], 70)

    def test_an_expired_deadline_opens_no_connection(self):
        error, log, _ = self.attempt([], lambda: 100, deadline=100)
        self.assertIsInstance(error, TimeoutError)
        self.assertEqual(log, [])

    def test_no_attempt_starts_after_a_sleep_passes_the_deadline(self):
        now = [0]
        connections = []

        def overshoot(delay):
            now[0] += 50

        def outcomes():
            while True:
                connections.append(now[0])
                yield psycopg.OperationalError

        error, _, _ = self.attempt(outcomes(), lambda: now[0], deadline=10, sleep=overshoot)
        self.assertIsInstance(error, TimeoutError)
        self.assertEqual(connections, [0])

    def test_no_attempt_starts_after_a_sleep_passes_the_retry_window(self):
        now = [0]
        connections = []
        failure = psycopg.errors.ConnectionFailure("broken")

        def overshoot(delay):
            now[0] = report_db.RETRY_SECONDS + 1

        def outcomes():
            while True:
                connections.append(now[0])
                yield failure

        error, _, _ = self.attempt(outcomes(), lambda: now[0], deadline=10 ** 9, sleep=overshoot)
        self.assertIs(error, failure)
        self.assertEqual(connections, [0])

    def test_statement_timeouts_are_retried(self):
        error, log, delays = self.attempt([psycopg.errors.QueryCanceled("timeout"), None])
        self.assertIsNone(error)
        self.assertEqual((len(log), delays), (2, [1]))

    def test_missing_dsn_fails_clearly(self):
        with patch.dict(os.environ, {"CALIBRATION_REPORT_DSN": " "}):
            with self.assertRaisesRegex(RuntimeError, "CALIBRATION_REPORT_DSN"):
                report_db.open_run("key", {}, {}, {})

    def test_calls_use_the_ingest_functions(self):
        with patch("report_db.call") as sent:
            report_db.open_run("key", {"title": "test"}, {}, {"total": 1}, deadline=5)
            report_db.put_points("key", [{"x": 1}], deadline=5)
            report_db.finish_run("key", "completed", {"total": 1})
        self.assertEqual(sent.call_args_list, [
            call("SELECT cr.open_run(%s, %s::json, %s::json, %s::json, %s)",
                 "key", {"title": "test"}, {}, {"total": 1}, "mgpusim", deadline=5),
            call("SELECT cr.put_points(%s, %s::json)", "key", [{"x": 1}], deadline=5),
            call("SELECT cr.finish_run(%s, %s, %s::json)", "key", "completed", {"total": 1}),
        ])


if __name__ == "__main__":
    unittest.main()
