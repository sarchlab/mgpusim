"""The clock-warmed refresh only replaces matching hardware observations."""
import gzip
import json
from collections import Counter
from statistics import median
import unittest

from workflow import reference_paths


class WarmedReferenceTest(unittest.TestCase):
    def test_refresh_preserves_launches_and_all_unmeasured_cases(self):
        previous = reference_paths("v1.2-original")
        revised = reference_paths("v1.2")
        counts = Counter()
        self.assertGreaterEqual(len(revised), len(previous))
        for old, new in zip(previous, revised[:len(previous)], strict=True):
            if old == new:
                continue
            with gzip.open(old, "rt") as f, gzip.open(new, "rt") as g:
                original, current = json.load(f), json.load(g)
            changed = 0
            for before, after in zip(original["series"], current["series"], strict=True):
                old_cases = before.pop("cases")
                new_cases = after.pop("cases")
                self.assertEqual(before, after)
                for a, b in zip(old_cases, new_cases, strict=True):
                    if a == b:
                        continue
                    self.assertEqual(b.pop("clock_warmup"), "vector_add")
                    samples = b.pop("measured_ns")
                    self.assertEqual(b.pop("repetitions"), 7)
                    self.assertEqual(len(samples), 7)
                    self.assertTrue(all(type(x) is int and x > 0 for x in samples))
                    a.pop("repetitions")
                    a.pop("measured_ns", None)
                    (la,), (lb,) = a.pop("launches"), b.pop("launches")
                    self.assertEqual(lb[-1], median(samples))
                    self.assertEqual(la[1:-1], lb[1:-1])
                    if la[0] != lb[0]:
                        self.assertEqual((la[0], lb[0]), ("byte_load_coalescing", "strided_access"))
                    self.assertEqual(a, b)
                    changed += 1
            self.assertEqual(changed, current["refresh"]["updated_cases"])
            counts[old.name] = changed
        self.assertEqual(counts, {
            "mi300x-strided-access.json.gz": 2760,
            "mi300x-vector-memory.json.gz": 24680,
            "mi300x-global-memory-concurrency.json.gz": 400,
            "mi300x-cu-issue.json.gz": 930,
        })
