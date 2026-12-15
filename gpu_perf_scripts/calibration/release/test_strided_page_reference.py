"""Check the page grid and release coverage independently of the collector."""
from itertools import product
import unittest

import build_strided_page_reference as page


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


if __name__ == "__main__":
    unittest.main()
