import gzip
import hashlib
import json
import unittest
from itertools import product
from pathlib import Path

from build_instruction_sequence_reference import OBJECT, build, check_clocks, template


def example():
    data = template()
    data.update(schema_version=1, benchmark_revision="a" * 40, cpu_verification="on",
                timer="rocprofv3 --kernel-trace", repetitions=7, rejected_cases=[], incomplete_cases=[])
    for series in data["series"]:
        for case in series["cases"]:
            case.update(vector_add_warmup=True, repetitions=7)
            case["launches"][0][-1] = 1000 + case["x"]
    return data


class InstructionSequence(unittest.TestCase):
    def test_embedded_object_matches_measured_binary(self):
        reference = Path(__file__).with_name("mi300x-instruction-sequence.json.gz")
        with gzip.open(reference, "rt") as src:
            data = json.load(src)
        self.assertEqual(hashlib.sha256(OBJECT.read_bytes()).hexdigest(), data["sources_sha256"][OBJECT.name])
        self.assertEqual(data["benchmark_revision"], "fe26857b80dbdcf64c80808c84213252a0e54dbe")

    def test_schedule(self):
        series = build(example())["series"]
        self.assertEqual(len(series), 384)
        configs = set()
        for row in series:
            params = row["parameters"]
            self.assertEqual(params["pattern"], "dependency_chain")
            self.assertEqual([c["x"] for c in row["cases"]], [1024, 4096, 16384])
            for case in row["cases"]:
                symbol, grid, _, _, group, _, _, duration = case["launches"][0]
                self.assertEqual(grid, group)
                self.assertEqual(group, params["num_waves"] * 64)
                self.assertEqual(duration, 1000 + case["x"])
                configs.add((symbol, group, case["x"]))
        self.assertEqual(len(configs), 1152)
        self.assertEqual({c[0] for c in configs}, {
            f"seq_{pair}_{mode}_g{gap}"
            for pair, mode, gap in product(
                ("valu_valu", "valu_salu", "valu_branch", "salu_valu", "salu_branch",
                 "valu_vmem", "valu_lds", "firstlane"),
                ("dependent", "independent"), (0, 1, 2, 3, 4, 8, 16, 64))})

    def test_rejects_mismatched_or_unverified_runs(self):
        for key, value in (("vector_add_warmup", False), ("repetitions", 6), ("args", []),
                           ("launches", [["other", 64, 1, 1, 64, 1, 1, 130]])):
            data = example()
            data["series"][0]["cases"][0][key] = value
            with self.subTest(key=key), self.assertRaises(ValueError):
                build(data)
        data = example()
        data["series"].pop()
        with self.assertRaises(ValueError):
            build(data)

    def test_clock_domain(self):
        records = [dict(event=e, gpu="MI300X", requested_mhz=1680, domains={
            f"GFX_{i}": dict(MIN_CLK=1680, MAX_CLK=1680) for i in range(8)})
                   for e in ("applied", "sample", "before_restore")]
        check_clocks(records)
        records[1]["domains"]["GFX_1"]["MIN_CLK"] = 1500
        with self.assertRaises(ValueError):
            check_clocks(records)
