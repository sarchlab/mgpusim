"""Check the native manifests, dispatch pairing and default lab/CI task pool."""

from collections import Counter
import gzip
from hashlib import sha256
import json
import unittest

import build_gfx942_diagnostics_reference as probes
import pool_plan
import workflow


EXPECTED = {
    "instruction_fetch_interference": (8, (0, 8, 16, 32, 64, 96, 128, 192, 256, 512)),
    "scalar_atomic_service": (120, (1, 8)),
    "scalar_polling": (37, (1, 8, 64)),
    "mfma_issue": (24, (64, 256, 1024, 4096)),
    "memory_return_interference": (32, (0, 1, 2, 4, 8, 16, 32, 64, 128, 256)),
}


# The v1.4 collector skipped four scalar polling points at 8 and
# nineteen MFMA points at 1024. The memory return plan is unchanged.
V14_OMITTED = {
    2300327, 2300328, 2300329, 2300420,
    2300480, 2300481, 2300482, 2300483, 2300486, 2300488, 2300489, 2300490,
    2300492, 2300493, 2300494, 2300495, 2300496, 2300498, 2300499, 2300500,
    2300501, 2300502, 2300503,
}


class Diagnostics(unittest.TestCase):
    def test_default_pool_matches_native_manifest(self):
        native, series = self.pool_manifest(workflow.read_reference(workflow.reference_paths("v1.2")),
                                            check_scaling=True)
        for digest, count in ((probes.PLAN_SHA256, 527), (probes.RETURN_SHA256, 320)):
            start = probes.FIRST_CASE[digest]
            manifest = [native[i] for i in range(start, start + count)]
            self.assertEqual(probes.check_plan(manifest), digest)
            with self.assertRaises(ValueError):
                probes.check_plan(manifest[:-1])
        self.assertEqual(len(native), 527 + 320)

        for case_id in V14_OMITTED:
            del native[case_id]
        current = workflow.pool_reference("mgpusim-mi300x-test")
        actual, retained = self.pool_manifest(current)
        self.assertEqual(actual, native)
        self.assertEqual(retained, [[i for i in ids if i not in V14_OMITTED] for ids in series])

    def pool_manifest(self, reference, *, check_scaling=False):
        selected = pool_plan.select(reference, None)
        groups = []
        counts = Counter()
        existing_ids = set()
        for series in selected.values():
            name = series["benchmark"]
            if name not in EXPECTED:
                existing_ids.update(c["case"] for c in series["cases"])
                continue
            counts[name] += 1
            self.assertEqual((series["kind"], series["sample"]), ("micro", name))
            groups.append([c["case"] for c in series["cases"]])
            if check_scaling:
                scaling = EXPECTED[name][1]
                if name == "memory_return_interference" and series["parameters"]["mode"] == "burst":
                    scaling = (0, 1, 2, 3, 4, 5, 6, 8, 12, 14)
                self.assertEqual(tuple(c["x"] for c in series["cases"]), scaling)
        self.assertEqual(counts, {name: spec[0] for name, spec in EXPECTED.items()})

        # Invert the actual scheduler tasks into the collector's keyed manifest.
        # The pinned digest includes all scalar layouts, symbols and geometries.
        plan = {}
        for i, _, idx, *_ in pool_plan.tasks(selected):
            series = selected[i]
            name = series["benchmark"]
            if name not in EXPECTED:
                continue
            case = series["cases"][idx]
            launch, = case["launches"]
            kernel, gx, gy, gz, bx, by, bz, duration = launch
            self.assertEqual((gy, gz, by, bz), (1, 1, 1, 1))
            self.assertGreater(duration, 0)
            self.assertEqual(case["repetitions"], 7 if check_scaling else 5)
            self.assertNotIn(case["case"], existing_ids)
            self.assertNotIn(case["case"], plan)
            params = {**series["parameters"], series["axis"]: case["x"]}
            plan[case["case"]] = dict(benchmark=name, axis=series["axis"], params=params,
                                      args=case["args"], kernel=kernel, grid_x=gx, group_x=bx)

        return plan, groups

    def test_measured_code_objects(self):
        for path, digest in ((probes.REFERENCE, probes.PLAN_SHA256),
                             (probes.RETURN_REFERENCE, probes.RETURN_SHA256)):
            with gzip.open(path, "rt") as src:
                ref = json.load(src)
            self.assertEqual(ref["manifest_sha256"], digest)
            self.assertTrue(ref["vector_add_warmup"])
            self.assertEqual(ref["hsaco_sha256"], {
                name: sha256((probes.OBJECTS / f"{name}.hsaco").read_bytes()).hexdigest()
                for name in {series["benchmark"] for series in ref["series"]}
            })

    def test_trace_validation(self):
        case = dict(benchmark="mfma_issue", axis="instructions", params=dict(instructions=64),
                    args=["-instructions=64"], kernel="mfma_fp8_c1", grid_x=64, group_x=64)
        hashes = {"mfma_issue": "a" * 64}
        traces = [dict(benchmark="mfma_issue", args="-instructions=64", kernel="mfma_fp8_c1",
                       grid_x=64, group_x=64, start_ns=10, end_ns=10 + i, rep=i,
                       sha256=hashes["mfma_issue"]) for i in range(1, 8)]
        row, = probes.collect_series([case], reversed(traces), hashes, 1)
        self.assertEqual(row["cases"][0]["launches"][0][-1], 4)
        for change in (dict(rep=1), dict(rep=8), dict(group_x=32), dict(grid_x=128),
                       dict(kernel="mfma_fp16_c1"), dict(end_ns=10), dict(sha256="b" * 64),
                       dict(args="-instructions=32")):
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, "Unexpected dispatch"):
                probes.collect_series([case], [*traces[:-1], dict(traces[-1], **change)], hashes, 1)
        with self.assertRaisesRegex(ValueError, "Missing measurements"):
            probes.collect_series([case], traces[:-1], hashes, 1)

    def test_platform(self):
        capture = ("HIP version: 7.17\nAMD clang version 24.0\n  version: 1.4.2\n"
                   "  rocm_version: 10.2.0\n  Name: gfx942\n  Marketing Name: AMD Instinct MI300X VF\n")
        self.assertEqual(probes.check_versions(capture)["rocprofv3"], "1.4.2")
        with self.assertRaises(ValueError):
            probes.check_versions(capture.replace("MI300X", "MI355X"))

    def test_clock_limits(self):
        domains = [f"  GFX_{i}:\n    CLK: 160 MHz\n    MIN_CLK: 1680 MHz\n    MAX_CLK: 1680 MHz\n"
                   for i in range(8)]
        text = "".join(domains)
        probes.check_clocks(text + "  VCLK_0:\n    MIN_CLK: 100 MHz\n")
        for bad in (text + domains[0], "".join(domains[:-1]), text.replace("1680", "1700", 1)):
            with self.assertRaises(ValueError):
                probes.check_clocks(bad)
