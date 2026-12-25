"""The release reference pairs like-shaped simulations with seven trace-only reads."""
import unittest

from build_cu_issue_reference import build


class CUReferenceTests(unittest.TestCase):
    def setUp(self):
        self.plan = [{
            "case": "store_8", "benchmark": "cu_vmem", "symbol": "cu_vmem_write_k4",
            "params": {"operation": "write", "shape": "k4_g8", "pattern": "rotate",
                       "rounds": 8, "vector_add_warmup": "false"},
        }]
        self.rows = [{"case": "store_8", "rep": rep, "tag": "time", "ok": True,
                      "kernel_ns": 12 + rep, "grid": [512, 1, 1], "workgroup": [64, 1, 1],
                      "kernel": "cu_vmem_write_k4"} for rep in range(7)]

    def test_release_case_matches_launch_and_median(self):
        result = build(self.plan, [*self.rows, {"case": "store_8", "tag": "pmc"}], "abc")
        series, = result["series"]
        self.assertEqual(series["axis"], "rounds")
        self.assertEqual(series["parameters"], {"shape": "k4_g8", "operation": "write", "pattern": "rotate"})
        case, = series["cases"]
        self.assertEqual(case["args"], ["-operation=write", "-pattern=rotate", "-rounds=8", "-shape=k4_g8"])
        self.assertEqual(case["launches"], [["cu_vmem_write_k4", 512, 1, 1, 64, 1, 1, 15]])

    def test_rejects_incomplete_or_repeated_runs(self):
        for rows in [self.rows[:-1], [*self.rows, self.rows[-1]]]:
            with self.assertRaises(ValueError):
                build(self.plan, rows, "abc")

    def test_rejects_wrong_workgroup_from_native(self):
        self.rows[2]["workgroup"] = [512, 1, 1]
        with self.assertRaises(ValueError):
            build(self.plan, self.rows, "abc")

    def test_v12_release_plan_covers_every_native_case(self):
        import workflow
        ref = workflow.read_reference(workflow.reference_paths("v1.2"))
        for name, expected in {"cu_loop": (33, 132), "cu_grid": (3, 30), "cu_vmem": (192, 768)}.items():
            jobs = workflow.matrix_jobs(ref, name)
            ids = [int(i) for job in jobs for i in job["series"].split()]
            self.assertEqual(len(ids), len(set(ids)))
            self.assertEqual(len(ids), expected[0])
            cases = [case for i in ids for case in ref["series"][i]["cases"]]
            self.assertEqual(len(cases), expected[1])
            self.assertTrue(all(len(case["measured_ns"]) == 7 for case in cases))
