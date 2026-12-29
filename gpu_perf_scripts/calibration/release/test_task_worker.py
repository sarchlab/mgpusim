"""Offline task-source worker and SLAIM bootstrap checks."""
import base64
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
import time
import unittest
from unittest.mock import Mock, patch

import pool_plan
import task_executor as executor
import task_stage
import task_worker as worker
from task_api import TaskAPIError


SHA = "a"*40
KEY = "mgpusim-mi300x-preview-42"
SOURCE = b"source"
DIGEST = hashlib.sha256(SOURCE).hexdigest()


def claim():
    files = {"source.tar.gz": {"url": executor.source_url(SHA), "sha256": DIGEST}}
    with patch.object(executor, "input_files", return_value=files):
        run = executor.work(KEY, SHA, 0, 0, "f"*64, {"cores": 1, "memoryMb": 8192})
    run.update(job="j", id="a", results=["result.json"])
    return {"runs": [run], "jobs": {"j": {"name": KEY, "files": files}}}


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
assert 'CALIBRATION_REPORT_WORKER_TOKEN' not in os.environ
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
            run = claim()["runs"][0]
            env = dict(run["env"], HOME=tmp, PATH=tmp+os.pathsep+os.environ["PATH"],
                       SLAIM_JOB_TOKEN="private", CALIBRATION_REPORT_WORKER_TOKEN="private")

            def launch():
                return subprocess.run(["sh", "-c", run["command"]], cwd=tmp, env=env,
                                      capture_output=True, text=True, timeout=15)

            self.assertIn("checksum mismatch", launch().stderr)
            env["SOURCE_SHA"] = hashlib.sha256(archive.read_bytes()).hexdigest()
            for _ in range(2):
                result = launch()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual((root/"result.json").read_text(), "OK")
                (root/"result.json").unlink()
                archive.unlink(missing_ok=True)

    def test_series_cache_and_configuration_fingerprint(self):
        case = dict(x=1, args=["-n=1"], launches=[["k", 1, 1, 1, 1, 1, 1, 2]])
        row = dict(benchmark="b", sample="s", parameters={}, cases=[case], kind="micro", axis="n")
        digest = next(pool_plan.tasks({0: row}))[3]
        env = dict(claim()["runs"][0]["env"], MGPU_FINGERPRINT=digest)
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


class GitHubWorkerTest(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        env = patch.dict(os.environ, RUNNER_TEMP=self.tmp.name, GITHUB_RUN_ID="42", TAG="",
                         GITHUB_SHA=SHA, RUN_KEYS=json.dumps([KEY]),
                         CALIBRATION_REPORT_WORKER_TOKEN="private", OTHER_SECRET="private")
        env.start()
        self.addCleanup(env.stop)
        self.api = Mock()
        self.response = claim()
        self.run = self.response["runs"][0]

    def process(self):
        worker.process(self.api, self.response, [KEY], SHA, Path(self.tmp.name), time.monotonic()+60, 7)

    def test_scope_and_revision(self):
        with patch("subprocess.check_output", return_value=SHA+"\n") as rev:
            self.assertEqual(worker.checkout(), ([KEY], SHA))
            self.assertNotIn("OTHER_SECRET", rev.call_args.kwargs["env"])
            with patch.dict(os.environ, RUN_KEYS=json.dumps(["mgpusim-mi300x-preview-43"])):
                with self.assertRaises(ValueError):
                    worker.checkout()
            rev.return_value = "d"*40
            with self.assertRaises(ValueError):
                worker.checkout()

    def test_refuse_foreign_or_unrecognized_claim(self):
        with patch("task_worker.execute") as execute:
            for bad in ({"command": "echo other"}, {"inputs": {}}, {"results": ["unexpected"]},
                        *({"env": {**self.run["env"], **addition}} for addition in (
                            {"PATH": "other"}, {"MGPU_REVISION": "b"*40}, {"MGPU_RUN_KEY": "other"},
                            {"MGPU_SERIES": "-1"}, {"MGPU_INDEX": "0 "}))):
                with patch.dict(self.run, bad):
                    self.process()
                self.assertEqual(self.api.post.call_args.args[1]["outcome"], "refused")
            execute.assert_not_called()

    def test_scoped_claim_and_fixed_command(self):
        info = {"project": "mgpusim", "capabilities": ["workerRunKeys", "labHandoff"]}
        self.api.post.side_effect = [info, self.response, {"ok": True}, {"runs": []}]
        body = b'{"values":[{"mgpusim":20}]}'

        def child(command, **kwargs):
            self.assertEqual(command[:4], [sys.executable, "-B", "-s", executor.HERE/"task_executor.py"])
            self.assertTrue(kwargs["start_new_session"])
            self.assertNotIn("private", kwargs["env"].values())
            command[-1].write_bytes(body)
            (command[-1].parent/"peak").write_text("312")
            process = Mock(returncode=0)
            process.wait.return_value = 0
            return Mock(__enter__=Mock(return_value=process), __exit__=Mock(return_value=False))

        with patch("task_worker.checkout", return_value=([KEY], SHA)), patch("subprocess.Popen", side_effect=child):
            worker.worker(self.api, time.time(), 7)
        info, first, reported, last = self.api.post.call_args_list
        self.assertEqual(info.args, ("worker-info", {}))
        self.assertEqual(first.args, ("claim", {"max": 1, "leaseSeconds": 2700, "runKeys": [KEY]}))
        self.assertEqual(last, first)
        action, report = reported.args
        self.assertEqual((action, report["id"], report["outcome"]), ("report", "a", "succeeded"))
        self.assertEqual(base64.b64decode(report["files"]["result.json"]), body)
        self.assertEqual(report["peakMemoryMb"], 312)

    def test_lost_lease_stops_process_group_without_reporting(self):
        process = Mock(pid=123, returncode=None)
        process.wait.side_effect = [subprocess.TimeoutExpired("simulation", 300), -9]
        self.api.post.return_value = {"gone": ["a"]}
        with patch("subprocess.Popen") as start, patch("os.killpg") as kill:
            start.return_value.__enter__.return_value = process
            self.process()
        self.api.post.assert_called_once_with(
            "renew", {"runs": [{"id": "a", "state": "running"}], "leaseSeconds": 2700})
        kill.assert_called_once_with(123, worker.signal.SIGKILL)

    def test_timeout_hands_off_and_fences_late_results(self):
        with patch("subprocess.Popen"), patch("task_worker.supervise", return_value=None):
            for code in (409, 410):
                self.api.post.side_effect = TaskAPIError("report", code)
                self.process()
                action, report = self.api.post.call_args.args
                self.assertEqual((action, report["outcome"], report["labOnly"]), ("report", "failed", True))
                self.assertEqual(report["files"], {})
            self.api.post.side_effect = TaskAPIError("report", 401)
            with self.assertRaises(TaskAPIError):
                self.process()
