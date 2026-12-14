import csv
import gzip
import hashlib
import itertools
import json
from pathlib import Path
import unittest

from build_h2d_overwrite_reference import GRIDS, READ, SIZES, STATES, TARGETS, build, shape
from workflow import REFERENCES, matrix_rows, paired_timings, read_reference


class H2DOverwriteTest(unittest.TestCase):
    def test_default_release_has_two_probes_in_every_case(self):
        reference = read_reference(REFERENCES)
        jobs = [r for r in matrix_rows(reference, "") if r["sample"] == "h2d_overwrite"]
        self.assertEqual(len(jobs), 8)
        seen = set()
        for job in jobs:
            row = reference["series"][job["id"]]
            state, dst, grid = (row["parameters"][key] for key in ("initial_state", "copy_target", "grid"))
            for case in row["cases"]:
                size = case["x"]
                key = state, dst, grid, size
                self.assertNotIn(key, seen)
                seen.add(key)
                self.assertEqual(case["repetitions"], 7)
                self.assertEqual(case["setup_launches"], [["h2d_prepare", *shape(size, "cfd5")]] +
                                 ([["h2d_prepare", *shape(768, "cfd5")]] if state == "swept" else []))
                self.assertEqual(len(case["launches"]), 2)
                for read in case["launches"]:
                    self.assertEqual(read[:-1], [READ, *shape(size, grid)])
                    self.assertGreater(read[-1], 0)
        self.assertEqual(seen, set(itertools.product(STATES, TARGETS, GRIDS, SIZES)))

    def test_raw_dispatches_rebuild_every_checked_in_median(self):
        path = Path(__file__).parent
        with gzip.open(path / "mi300x-h2d-overwrite.json.gz", "rt") as file:
            archived = json.load(file)
        raw = path / archived["raw_input"]["name"]
        self.assertEqual(hashlib.sha256(raw.read_bytes()).hexdigest(), archived["raw_input"]["sha256"])
        manifest = json.loads((path / "mi300x-h2d-overwrite-measured-elf.json").read_text())
        self.assertEqual(archived["measured_executable_sha256"], manifest["exe_sha256"])
        measured = {name: obj["sha256"] for name, obj in manifest["embedded"].items()}
        self.assertEqual(archived["measured_object_sha256"], measured)
        objects = path.parents[2] / "amd/benchmarks/microbench/globalmemoryconcurrency"
        for name, measured_hash in measured.items():
            digest = hashlib.sha256((objects / (name + ".hsaco")).read_bytes()).hexdigest()
            self.assertEqual(archived["simulator_object_sha256"][name], digest)
            self.assertEqual(digest, measured_hash)
        with gzip.open(raw, "rt") as file:
            self.assertEqual(build(csv.DictReader(file)), archived["series"])

    def test_setup_is_checked_before_pairing_identical_reads(self):
        setup = [["h2d_prepare", *shape(80, "cfd5")], ["h2d_prepare", *shape(768, "cfd5")]]
        probes = [[READ, *shape(80, "fixed8"), value] for value in (200, 100)]
        launches = [[*r, 1000] for r in setup] + probes
        names = {r[0]: r[0] for r in launches}

        def paired(candidate):
            return paired_timings("h2d_overwrite", probes, candidate, names, setup)

        self.assertEqual(paired(launches), [200, 100])
        for invalid in (launches[1:], launches[:-1], [launches[1], launches[0], *probes]):
            self.assertEqual(paired(invalid), [None, None])
