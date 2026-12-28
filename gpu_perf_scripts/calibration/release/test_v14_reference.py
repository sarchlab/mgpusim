"""The measured MI300X plan and simulator replay must cover the same cases."""

import gzip
from hashlib import sha256
import json
import unittest

import workflow


class MI300XReferenceTest(unittest.TestCase):
    def test_capture(self):
        self.assertEqual(workflow.HARDWARE_VALUE_NAME, "MI300X v1.4 kernel time (median)")
        source, supplement = workflow.reference_paths("v1.4")
        self.assertEqual(supplement.name, "mi300x-dispatch-variants.json.gz")
        self.assertEqual(source.name, "mi300x-v1.4.json.gz")
        self.assertEqual(sha256(source.read_bytes()).hexdigest(),
                         "6893cb1284626c12522e9e90199aa217af73cc8d76068f4754c707ede2f1a357")
        with gzip.open(source) as stream:
            ref = json.load(stream)
        self.assertEqual(ref["version"], "v1.4")
        self.assertEqual(ref["gpu"], "MI300X")
        self.assertEqual(ref["repetitions"], 7)
        self.assertIs(ref["vector_add_warmup"], False)
        cases = [case for row in ref["series"] for case in row["cases"]]
        self.assertEqual(len(cases), ref["configurations"])
        self.assertEqual(len(cases), 46956)
        for case in cases:
            self.assertEqual(case["repetitions"], 7)
            self.assertIs(case["vector_add_warmup"], False)
            self.assertTrue(case["launches"])
            self.assertTrue(all(type(d[-1]) is int and d[-1] > 0 for d in case["launches"]))

    def test_release_replays_each_selected_template_once(self):
        reference = workflow.read_reference(workflow.reference_paths("v1.4"))
        selected = {}
        for batch in workflow.matrix_batches(workflow.matrix_jobs(reference, None)):
            for job in batch["jobs"]:
                rows = workflow.select_series(reference, workflow.series_ids(job["series"]), job.get("part", "all"))
                for row in rows.values():
                    self.assertEqual(job["sample"], row["sample"])
                    for case in row["cases"]:
                        key = row["benchmark"], case["case"]
                        self.assertNotIn(key, selected)
                        selected[key] = row, case
        self.assertEqual(len(selected), 46984)

        # The main campaign reuses v1.2 templates. New benchmarks carry
        # their replay templates in the supplemental captures.
        for source in (*workflow.reference_paths("v1.2"), *workflow.reference_paths("v1.4")[1:]):
            for old in workflow.read_reference([source])["series"]:
                for template in old["cases"]:
                    key = old["benchmark"], template["case"]
                    if key in selected:
                        row, case = selected.pop(key)
                        self.check_replay(old, template, row, case)
        self.assertFalse(list(selected)[:5])

    def check_replay(self, old, template, row, case):
        for field in ("sample", "parameters", "axis", "kind", "kernel_symbols"):
            self.assertEqual(row.get(field), old.get(field))
        for field in ("x", "parameters", "setup_launches"):
            self.assertEqual(case.get(field), template.get(field))
        args = template["args"].copy()
        if row["benchmark"] == "l2_index_placement":
            self.assertEqual(len(case["measured_slots"]), 7)
            self.assertIn(case["replay_rep"], range(1, 8))
            slot = case["measured_slots"][case["replay_rep"] - 1]
            args[-1] = f"-slot={slot}"
        self.assertEqual(case["args"], args)
        expected = [dispatch[:-1] for dispatch in template["launches"]]
        if row["benchmark"] == "strided_read":
            for launch in expected:
                if launch[0] == "byte_load_coalescing":
                    launch[0] = "strided_access"
        self.assertEqual([dispatch[:-1] for dispatch in case["launches"]], expected)
