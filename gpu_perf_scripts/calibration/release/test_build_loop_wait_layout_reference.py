"""Check the layout sweep's schedule and native measurement inputs before reduction."""

from itertools import product
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from build_loop_wait_layout_reference import build_series, check_clock


class LoopWaitLayoutTests(unittest.TestCase):
    def setUp(self):
        self.plan, self.rows = [], []
        for offset, threads, iterations in product(range(0, 257, 4), (64, 1024), (64, 128, 256, 512)):
            sample = "loop_wait"
            symbol = f"lw_entry_offset_{offset}_v_add_u32_k2"
            placement = {"layout": f"entry_offset_{offset}"}
            self.plan.append({"benchmark": sample, "symbol": symbol, "params": {
                "instruction": "v_add_u32", "ops_per_iter": 2, "num_blocks": 1,
                "iterations": iterations, "threads_per_block": threads, "vector_add_warmup": "false", **placement,
            }})
            for rep in range(7):
                self.rows.append({
                    "offset": offset, "threads": threads, "iterations": iterations, "sample": sample,
                    "symbol": symbol, "grid": threads, "workgroup": threads,
                    "start_ns": 100, "end_ns": 110 + rep, "ns": 10 + rep, "rep": rep,
                })

    def test_reduces_seven_kernel_traces(self):
        series = build_series(self.plan, reversed(self.rows))
        self.assertEqual(len(series), 130)
        self.assertEqual(series[0]["parameters"], {"loop_head_offset": 0, "threads_per_block": 64})
        case = series[0]["cases"][0]
        self.assertEqual(case["launches"], [["lw_entry_offset_0_v_add_u32_k2", 64, 1, 1, 64, 1, 1, 13]])
        self.assertEqual(case["measured_ns"], list(range(10, 17)))
        self.assertCountEqual(case["args"], ["-instruction=v_add_u32", "-ops-per-iter=2", "-num-blocks=1",
                                             "-threads-per-block=64", "-iterations=64", "-layout=entry_offset_0"])

    def test_rejects_missing_or_duplicate_repetition(self):
        for rows in (self.rows[:-1], [*self.rows, self.rows[-1]]):
            with self.assertRaises(ValueError):
                build_series(self.plan, rows)

    def test_rejects_wrong_dispatch_or_interval(self):
        for change in ({"symbol": "another_kernel"}, {"workgroup": 512}, {"ns": 9}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                build_series(self.plan, [{**self.rows[0], **change}, *self.rows[1:]])

    def test_rejects_unknown_measurement_or_incomplete_schedule(self):
        with self.assertRaisesRegex(ValueError, "Unknown measurement"):
            build_series(self.plan, [{**self.rows[0], "offset": 3}, *self.rows[1:]])
        with self.assertRaisesRegex(ValueError, "schedule"):
            build_series(self.plan[:-1], self.rows)

    def test_all_eight_xcd_clock_limits_must_match(self):
        clocks = [f"GFX_{i}:\n  CLK: 1680 MHz\n  MIN_CLK: 1680 MHz\n  MAX_CLK: 1680 MHz\n" for i in range(8)]
        with TemporaryDirectory() as temp:
            path = Path(temp) / "clock.txt"
            path.write_text("".join(clocks))
            check_clock(path)
            clocks[3] = clocks[3].replace("MIN_CLK: 1680", "MIN_CLK: 1200")
            path.write_text("".join(clocks))
            with self.assertRaises(ValueError):
                check_clock(path)
