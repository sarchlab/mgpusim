import csv
import gzip
from hashlib import sha256
import json
import unittest

from build_block_handoff_reference import DISPATCHES, OBJECT, REFERENCE, SERIES, SIZES, build
from build_xcd_line_handoff_reference import BENCHMARK, REPETITIONS, ROLES
from workflow import REFERENCES, matrix_batches, matrix_jobs, read_reference


def synthetic_rows():
    for idx, (producer, consumer, (target, rotation), width) in enumerate(SERIES):
        for size in SIZES:
            for rep in REPETITIONS:
                for i, role in enumerate(ROLES):
                    ns = rep + 20*i
                    start = 10 + 100*i
                    yield dict(pattern="block_handoff", producer_op=producer, consumer_op=consumer,
                               consumer_buffer=target, rotation=rotation, bytes_per_wave=width, payload_kib=size,
                               kernel=role, kernel_symbol=f"xcd_block_{role}_{(producer, consumer)[i]}",
                               num_blocks=size*1024//width, threads_per_block=64, repetition=rep,
                               dispatch_id=i+1, queue_id="7", agent_id="1", start_ns=start, end_ns=start+ns,
                               duration_ns=ns, raw_dir=f"{idx}_{size}_{rep}")


class TestBlockHandoff(unittest.TestCase):
    def test_pair_medians_and_matrix_coverage(self):
        series = build(synthetic_rows())
        self.assertEqual(len(series), 72)
        ref = read_reference(REFERENCES)
        for s in series:
            for c in s["cases"]:
                self.assertEqual([l[-1] for l in c["launches"]], [4, 24])
        if REFERENCE.exists():
            self.assertIn(REFERENCE, REFERENCES)
            with gzip.open(REFERENCE, "rt") as file:
                published = json.load(file)
            with gzip.open(DISPATCHES, "rt") as file:
                self.assertEqual(build(csv.DictReader(file)), published["series"])
            self.assertEqual(sha256(OBJECT.read_bytes()).hexdigest(), published["object_sha256"])
            self.assertEqual(sha256(DISPATCHES.read_bytes()).hexdigest(), published["raw_input"]["sha256"])
        else:
            # The planner can be exercised locally before collecting any hardware traces.
            ref["series"].extend(series)
        planned = []
        legacy = 0
        for batch in matrix_batches(matrix_jobs(ref, None)):
            for job in batch["jobs"]:
                if job["sample"] != BENCHMARK:
                    continue
                for index in job["series"].split():
                    s = ref["series"][int(index)]
                    p = s["parameters"]
                    if p.get("pattern") != "block_handoff":
                        legacy += len(s["cases"])
                        continue
                    self.assertEqual([c["x"] for c in s["cases"]], list(SIZES))
                    for c in s["cases"]:
                        self.assertEqual(len(c["launches"]), 2)
                        flags = dict(p, payload_kib=c["x"])
                        self.assertCountEqual(c["args"], [f"-{k.replace('_', '-')}={v}" for k, v in flags.items()])
                        planned.append(tuple(c["args"]))
        self.assertEqual(legacy, 156)
        self.assertEqual(len(set(planned)), 1584)
        self.assertEqual(len(planned), 1584)

    def test_incomplete_and_mismatched(self):
        rows = list(synthetic_rows())
        with self.assertRaisesRegex(ValueError, "missing"):
            build(rows[:-1])
        for field, value in (("queue_id", "8"), ("raw_dir", "other"), ("dispatch_id", 1),
                             ("kernel_symbol", "diagnostic"), ("threads_per_block", 128), ("end_ns", 0)):
            with self.subTest(field=field), self.assertRaises(ValueError):
                build([rows[0], dict(rows[1], **{field: value}), *rows[2:]])
