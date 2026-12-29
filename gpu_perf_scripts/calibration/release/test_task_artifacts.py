"""Offline checks for native calibration delivery."""
from contextlib import redirect_stdout
import hashlib
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import task_artifacts as artifacts
import task_executor


class TaskArtifactsTest(unittest.TestCase):
    def test_four_official_runtimes_match_native_targets(self):
        targets = artifacts.slaim_artifacts.TARGETS
        self.assertEqual(set(targets), set(task_executor.TARGETS))
        files = artifacts.runtime_files()
        self.assertEqual(len(files), 4)
        self.assertEqual(len({v["sha256"] for v in files.values()}), 4)
        for target in targets:
            spec = files[f"runtime-{target}.tar.gz"]
            arch = "aarch64" if target.endswith("arm64") else "x86_64"
            system = "unknown-linux-gnu" if target.startswith("linux") else "apple-darwin"
            self.assertTrue(spec["url"].startswith("https://github.com/astral-sh/python-build-standalone/"))
            self.assertTrue(spec["url"].endswith(f"-{arch}-{system}-install_only_stripped.tar.gz"))
            self.assertRegex(spec["sha256"], r"^[a-f0-9]{64}$")

    def test_two_devices_build_one_copy_of_each_selected_sample_per_platform(self):
        def reference(key):
            return {"series": [
                {"benchmark": "test", "sample": "common"},
                {"benchmark": "test", "sample": key.split("-")[1]},
                {"benchmark": "skip", "sample": "other"},
            ]}

        def binary(options, revision, sample, target):
            self.assertIsNone(options.simulation_root)
            self.assertEqual(revision, "a"*40)
            return f"{sample}-{target}.gz".encode()

        with patch.object(artifacts.workflow, "pool_reference", side_effect=reference):
            names = artifacts.samples("both", "test")
        self.assertEqual(names, ["common", "mi300x", "mi355x"])
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), \
                patch.object(artifacts.slaim_artifacts, "build", side_effect=binary) as compile_sample:
            path = Path(tmp) / "build"
            artifacts.build("a"*40, names, path)
            self.assertEqual(compile_sample.call_count, 12)
            self.assertEqual(len(list(path.glob("*.gz"))), 12)
            manifest = json.loads((path / "manifest.json").read_text())
            self.assertEqual(manifest["revision"], "a"*40)
            self.assertEqual(len(manifest["files"]), 12)
            for f in path.glob("*.gz"):
                self.assertEqual(f.read_bytes(), f.name.encode())
                digest = hashlib.sha256(f.read_bytes()).hexdigest()
                self.assertEqual(manifest["files"][f.name], {"sha256": digest})
            with self.assertRaises(FileExistsError):
                artifacts.build("a"*40, names, path)

    def test_build_failure_never_emits_a_manifest(self):
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), \
                patch.object(artifacts.slaim_artifacts, "build", side_effect=[b"ok", OSError()]):
            path = Path(tmp) / "build"
            with self.assertRaises(OSError):
                artifacts.build("a"*40, ["empty_kernel"], path)
            self.assertFalse((path / "manifest.json").exists())
