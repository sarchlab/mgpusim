"""Validate the L2 probe reference builder against the benchmark geometry."""

import unittest

from build_l2_index_probe_reference import SAMPLE, build_series, configurations, expected


class ProbeTests(unittest.TestCase):
    def test_reject_invalid_trace(self):
        row = dict(pattern="xor", layout="single", base_count=17, steps=2049, start=0, last=2377728,
                   checksum=28534784, kernel=SAMPLE, grid_x=1, workgroup_x=1, repetition=1,
                   start_ns=100, end_ns=900, ns=800)
        self.assertEqual(expected("xor", "single", 17), (2049, 0, 2377728, 28534784))
        with self.assertRaisesRegex(ValueError, "duplicate"):
            build_series([row, row])
        with self.assertRaisesRegex(ValueError, "seven traces"):
            build_series([row])
        for invalid, problem in (dict(checksum=0), "walk"), (dict(ns=1), "duration"), (dict(grid_x=2), "dispatch"):
            with self.subTest(invalid), self.assertRaisesRegex(ValueError, problem):
                build_series([dict(row, **invalid)])

    def test_manifest(self):
        traces = []
        for p, layout, count in configurations():
            steps, start, last, checksum = expected(p, layout, count)
            traces.extend(dict(pattern=p, layout=layout, base_count=count, steps=steps, start=start, last=last,
                               checksum=checksum, kernel=SAMPLE, grid_x=1, workgroup_x=1, repetition=i,
                               start_ns=100, end_ns=100+i, ns=i) for i in range(1, 8))
        series = build_series(reversed(traces))
        self.assertEqual(len(series), 9)
        seen = []
        for row in series:
            self.assertEqual((row["axis"], len(row["cases"])), ("base_count", 24))
            p = row["parameters"]
            for case in row["cases"]:
                pattern, layout, count = p["pattern"], p["layout"], case["x"]
                seen.append((pattern, layout, count))
                self.assertEqual(case["args"], [f"-pattern={pattern}", f"-layout={layout}", f"-base-count={count}"])
                self.assertEqual(case["measured_ns"], list(range(1, 8)))
                self.assertEqual(case["launches"], [[SAMPLE, 1, 1, 1, 1, 1, 1, 4]])
        self.assertEqual(seen, list(configurations()))
