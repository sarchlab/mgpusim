"""Offline checks for SLAIM source staging, replay and result validation."""
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import pool_plan
import task_executor as executor


SHA = "a"*40
KEY = "mgpusim-mi300x-preview-42"
SOURCE = b"source"
DIGEST = hashlib.sha256(SOURCE).hexdigest()


def sample_work():
    files = {"source.tar.gz": {"url": executor.source_url(SHA), "sha256": DIGEST}}
    with patch.object(executor, "input_files", return_value=files):
        return executor.work(KEY, SHA, 0, 0, "f"*64, {"cores": 1, "memoryMb": 8192})


class SourceTest(unittest.TestCase):
    def test_pin_one_source(self):
        executor.input_files.cache_clear()
        self.addCleanup(executor.input_files.cache_clear)
        with patch.object(executor, "urlopen", return_value=io.BytesIO(SOURCE)) as download:
            for device in ("mi300x", "mi355x"):
                run = executor.work(KEY.replace("mi300x", device), SHA, 1, 0, "d"*64, {})
                self.assertEqual(run["env"]["SOURCE_SHA"], DIGEST)
            download.assert_called_once_with("https://codeload.github.com/sarchlab/mgpusim/tar.gz/" + SHA,
                                             timeout=120)
            with self.assertRaises(ValueError):
                executor.input_files("main")

    def test_native_slaim_command_checks_digest_caches_source_and_strips_tokens(self):
        script = b"""from pathlib import Path
import os, sys
assert 'SLAIM_JOB_TOKEN' not in os.environ
assert 'CALIBRATION_REPORT_CI_TOKEN' not in os.environ
assert os.environ['MGPU_SERIES'] == '0'
assert os.environ['MGPUSIM_LAB_WORKER'] == '1'
Path(sys.argv[-1]).write_text('OK')
"""
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root/"python3").symlink_to(sys.executable)
            archive = root/"source.tar.gz"
            with tarfile.open(archive, "w:gz") as tar:
                f = tarfile.TarInfo(f"mgpusim-{SHA}/gpu_perf_scripts/calibration/release/task_executor.py")
                f.size = len(script)
                tar.addfile(f, io.BytesIO(script))
            run = sample_work()
            env = dict(run["env"], HOME=tmp, PATH=tmp+os.pathsep+os.environ["PATH"],
                       SLAIM_JOB_TOKEN="private", CALIBRATION_REPORT_CI_TOKEN="private")

            def launch():
                return subprocess.run(["sh", "-c", run["command"]], cwd=tmp, env=env,
                                      capture_output=True, text=True, timeout=15)

            original = root/"original"
            archive.rename(original)
            archive.symlink_to(original)
            self.assertIn("regular staged", launch().stderr)
            self.assertTrue(archive.is_symlink())
            archive.unlink()
            source = original.read_bytes()
            archive.write_bytes(source)
            self.assertIn("checksum mismatch", launch().stderr)
            self.assertFalse(archive.exists())
            env["SOURCE_SHA"] = hashlib.sha256(source).hexdigest()
            # A hit uses the verified source even if the staged file is not
            # readable as an archive. The task copy is always discarded.
            for data in (source, b"not used"):
                archive.write_bytes(data)
                result = launch()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual((root/"result.json").read_text(), "OK")
                (root/"result.json").unlink()
                self.assertFalse(archive.exists())
                self.assertEqual(original.read_bytes(), source)

    def test_series_cache_and_configuration_fingerprint(self):
        case = dict(x=1, args=["-n=1"], launches=[["k", 1, 1, 1, 1, 1, 1, 2]])
        row = dict(benchmark="b", sample="s", parameters={}, cases=[case], kind="micro", axis="n")
        digest = next(pool_plan.tasks({0: row}))[3]
        env = dict(sample_work()["env"], MGPU_FINGERPRINT=digest)
        with TemporaryDirectory() as tmp, patch("workflow.pool_reference", return_value={"series": [row]}) as read:
            cache = Path(tmp)
            self.assertEqual(executor.selected(cache, env), (row, case))
            for bad in ({"MGPU_SERIES": "1"}, {"MGPU_INDEX": "-1"}, {"MGPU_FINGERPRINT": "0"*64}):
                with self.assertRaises(ValueError):
                    executor.selected(cache, {**env, **bad})
            read.assert_called_once_with(KEY)
        with patch("workflow.kernel_names", return_value={"k": "k"}):
            result = dict(status="complete", launches=case["launches"])
            self.assertEqual(executor.values(row, case, result), {"values": [{"mgpusim": 2}]})
            with self.assertRaises(ValueError):
                executor.values(row, case, dict(result, launches=[]))
            with self.assertRaises(ValueError):
                executor.values(row, case, dict(result, status="timeout", reason="partial"))

    def test_publish_only_complete_results_in_launch_order(self):
        case = dict(x=1, args=[], launches=[["k", 1, 1, 1, 1, 1, 1, time] for time in (120, 110)])
        row = dict(benchmark="b", sample="s", parameters={}, cases=[case], kind="micro", axis="n",
                   device="mi355x", kernel_symbols={"k": "k"})
        with TemporaryDirectory() as tmp, patch.dict(os.environ, MGPU_SERIES="1"), \
                patch("task_executor.selected", return_value=(row, case)), \
                patch("sample_build.prepare", return_value=("sample", {})), patch("workflow.run_case") as run:
            cache = Path(tmp)
            output = cache/"result.json"
            run.return_value = dict(status="complete", launches=case["launches"][:1])
            with self.assertRaises(ValueError):
                executor.execute(cache, output)
            self.assertFalse(output.exists())
            run.return_value = dict(status="complete", launches=case["launches"])
            executor.execute(cache, output)
            self.assertEqual(json.loads(output.read_text()), {"values": [{"mgpusim": 120}, {"mgpusim": 110}]})
            self.assertFalse(run.call_args.kwargs["recover_prefix"])
            self.assertEqual(run.call_args.kwargs["device"], "mi355x")
