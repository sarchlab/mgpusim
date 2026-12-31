"""Check page and tile grids and release coverage independently of the collector."""
import copy
import gzip
from itertools import product
import json
from pathlib import Path
import unittest

import build_strided_page_reference as page
import pool_plan
from workflow import matrix_batches, matrix_jobs, read_reference, reference_paths, series_ids


def expected():
    for name in ("strided_read", "strided_write"):
        configurations = [(4, s * 1024, "T", 1) for s in range(192, 385, 8)]
        configurations += [(2, s * 1024, "T", 1) for s in range(384, 769, 16)]
        configurations += [(w, s * 1024, policy, 1)
                           for w, s in [(2, 2048), (4, 1024), (8, 512), (16, 256)]
                           for policy in ("T", "NT")]
        configurations += [(4, s, "T", 1) for s in (520192, 524288, 524416, 528384, 532480)]
        if name == "strided_read":
            configurations += [(4, 524288, "T", groups) for groups in (8, 16, 32, 64, 128, 304)]
        for (waves, stride, policy, groups), x in product(configurations, (64, 512)):
            # Every stride is a multiple of 128 bytes and never exceeds 2 MiB.
            # No virtual regions can be skipped between the first and last lane.
            last_byte = waves * (63 * stride + 128) - 125
            yield dict(benchmark=name, sweep="page", wave_layout="private", lane_stride_bytes=stride,
                       num_waves=waves, num_blocks=groups, cache_policy=policy, rounds=x,
                       pages_2mib=1 + (last_byte >> 21))


class PageReferenceTest(unittest.TestCase):
    def test_grid(self):
        cases = list(expected())
        self.assertEqual(len({page.identity(c) for c in cases}), 264)
        plan = page.simulation_plan(cases)
        self.assertEqual(len(plan), 132)
        self.assertEqual(sum(s["benchmark"] == "strided_read" for s in plan), 69)
        for row in plan:
            self.assertEqual([c["x"] for c in row["cases"]], [64, 512])
        with self.assertRaises(ValueError):
            page.simulation_plan(cases[:-1])

    def test_invalid_trace(self):
        cases = list(expected())
        plan = page.simulation_plan(cases)
        first = cases[0]
        valid = [dict(first, rep=i, start_ns=100, end_ns=100+i, block_x=256,
                      grid_x=256, kernel="strided_access") for i in range(1, 8)]
        for invalid in (dict(rep=1), dict(block_x=128), dict(grid_x=512), dict(end_ns=99),
                        dict(kernel="strided_store"), dict(num_waves=8)):
            with self.subTest(invalid=invalid), self.assertRaisesRegex(ValueError, "Unexpected dispatch"):
                page.add_measurements(plan, cases, [*valid[:-1], dict(valid[-1], **invalid)])
        with self.assertRaisesRegex(ValueError, "Missing measurements"):
            page.add_measurements(plan, cases, valid[:-1])

    def test_v12_plan(self):
        reference = read_reference(reference_paths("v1.2"))
        jobs = [job for batch in matrix_batches(matrix_jobs(reference, None)) for job in batch["jobs"]]
        selected = [reference["series"][n] for job in jobs for n in series_ids(job["series"])]
        rows = [s for s in selected if s["benchmark"] in page.KERNELS and s["parameters"].get("sweep") == "page"]
        self.check_reference("page", rows, page.simulation_plan(list(expected())))

    def test_tile_pool(self):
        cases = []
        layouts = [(1, "shared"), (4, "shared"), (4, "private"), (16, "shared"), (16, "private")]
        for bench, width, pitch, (waves, layout) in product(
                page.KERNELS, [2, 4, 8, 16], [256, 384, 448, 512, 576, 1024], layouts):
            orders = ["linear"]
            if width == 8 and pitch in (448, 512) and waves in (1, 16) and layout == "shared":
                orders.append("interleave")
            for order, rounds in product(orders, [1, 8, 64, 512]):
                cases.append(dict(benchmark=bench, sweep="tile", num_blocks=1, cache_policy="T",
                                  tile_width=width, row_stride_bytes=pitch, num_waves=waves, wave_layout=layout,
                                  lane_order=order, rounds=rounds))
        self.assertEqual(len(set(map(page.identity, cases))), 992)
        reference = read_reference(reference_paths("v1.2"))
        selected = pool_plan.select(reference, None)
        tiles = {i: s for i, s in selected.items() if s["parameters"].get("sweep") == "tile"}
        tasks = [(i, idx, fingerprint) for i, _, idx, fingerprint, *_ in pool_plan.tasks(selected) if i in tiles]
        self.assertEqual(len(tasks), 992)
        self.assertEqual(len({key for _, _, key in tasks}), 992)
        self.assertCountEqual([tiles[i]["cases"][idx]["case"] for i, idx, _ in tasks],
                              range(page.TILE_FIRST_ID, page.TILE_FIRST_ID + 992))
        self.check_reference("tile", tiles.values(), page.simulation_plan(cases))

    def check_reference(self, sweep, rows, wanted):
        path = Path(__file__).with_name(f"mi300x-strided-{sweep}.json.gz")
        with gzip.open(path, "rt") as stream:
            baseline = json.load(stream)
        page.check_objects(baseline["provenance"]["sha256"], sweep)
        actual = copy.deepcopy(sorted(rows, key=lambda r: r["cases"][0]["case"]))
        for row in actual:
            fixed = row["parameters"]
            threads = fixed["num_waves"] * 64
            grid = fixed.get("num_blocks", 1) * threads
            for case in row["cases"]:
                self.assertEqual(case.pop("repetitions"), 7)
                timings = case.pop("measured_ns")
                self.assertEqual(len(timings), 7)
                self.assertGreater(min(timings), 0)
                self.assertEqual(case.pop("launches"), [
                    [page.KERNELS[row["benchmark"]], grid, 1, 1, threads, 1, 1, sorted(timings)[3]]
                ])
        self.assertEqual(actual, wanted)


if __name__ == "__main__":
    unittest.main()
