"""Offline checks for native calibration delivery."""
from contextlib import redirect_stdout
import base64
import hashlib
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

import task_api
import task_artifacts as artifacts
import task_executor


class TaskArtifactsTest(unittest.TestCase):
    def test_four_official_runtimes_match_native_targets(self):
        targets = artifacts.sample_build.TARGETS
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

        with patch.object(artifacts.workflow, "pool_reference", side_effect=reference):
            names = artifacts.samples("both", "test")
        self.assertEqual(names, ["common", "mi300x", "mi355x"])

        def archive(cmd, **kwargs):
            self.assertIn("--prefix=mgpusim-" + "a"*40 + "/", cmd)
            Path(cmd[cmd.index("-o")+1]).write_bytes(b"source")

        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), \
                patch.object(artifacts.sample_build, "compile_native", return_value=b"bin") as compile_sample, \
                patch.object(artifacts.subprocess, "run", side_effect=archive), \
                patch.object(artifacts, "urlopen", side_effect=lambda *a, **k: io.BytesIO(b"python")), \
                patch.object(artifacts, "PYTHON", {t: (t, hashlib.sha256(b"python").hexdigest())
                                                  for t in task_executor.TARGETS}):
            path = Path(tmp) / "build"
            artifacts.build("a"*40, names, path)
            self.assertEqual(compile_sample.call_count, 12)
            manifest = json.loads((path / "manifest.json").read_text())
            self.assertEqual(manifest["revision"], "a"*40)
            self.assertEqual(len(manifest["files"]), 12 + 4 + 2)
            for name, digest in manifest["files"].items():
                self.assertEqual(digest, hashlib.sha256((path / name).read_bytes()).hexdigest())

            api = Mock()
            api.post.return_value = {"ready": True}
            artifacts.upload("a"*40, names, path, api)
            published = path / "published.json"
            self.assertEqual(json.loads(published.read_text()), manifest)
            self.assertEqual(api.post.call_count, 18)
            for action, data in (call.args for call in api.post.call_args_list):
                self.assertEqual(action, "prepare-artifact")
                self.assertEqual(data["bytes"], (path/data["name"]).stat().st_size)
                self.assertEqual(data["sha256"], manifest["files"][data["name"]])

            api.post.side_effect = task_api.TaskAPIError("prepare-artifact", 409)
            with self.assertRaises(task_api.TaskAPIError):
                artifacts.upload("a"*40, names, path, api)
            self.assertFalse(published.exists())
            api.post.side_effect = None
            for name in ("source.tar.gz", "stage.sh", "runtime-linux_arm64.tar.gz", "common-macos_arm64.gz"):
                original = (path / name).read_bytes()
                (path / name).write_bytes(b"!" * len(original))
                with self.assertRaises(ValueError):
                    artifacts.upload("a"*40, names, path, api)
                self.assertFalse(published.exists())
                (path / name).write_bytes(original)
            with self.assertRaises(ValueError):
                artifacts.upload("f"*40, names, path, api)
            with self.assertRaises(ValueError):
                artifacts.upload("a"*40, ["common"], path, api)

    @patch("task_artifacts.time.sleep")
    def test_reject_truncated_or_tampered_runtimes(self, sleep):
        with tempfile.TemporaryDirectory() as tmp, patch("task_artifacts.urlopen") as download:
            spec = artifacts.runtime_files()["runtime-macos_arm64.tar.gz"]
            download.side_effect = [TimeoutError(), io.BytesIO(b"partial"), io.BytesIO(b"other")]
            with self.assertRaises(OSError):
                artifacts.download_runtime(spec, Path(tmp) / "runtime")
            self.assertEqual(download.call_count, 3)

    def test_build_failure_never_emits_a_manifest(self):
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), \
                patch.object(artifacts.sample_build, "compile_native", side_effect=[b"ok", OSError()]):
            path = Path(tmp) / "build"
            with self.assertRaises(OSError):
                artifacts.build("a"*40, ["empty_kernel"], path)
            self.assertFalse((path / "manifest.json").exists())


class UploadTest(unittest.TestCase):
    body = b"sample"
    digest = hashlib.sha256(body).hexdigest()

    def grant(self):
        return {"ready": False, "url": "https://store.example/key?sign=private", "headers": {
            "content-length": str(len(self.body)), "if-none-match": "*",
            "x-amz-checksum-sha256": base64.b64encode(bytes.fromhex(self.digest)).decode(),
            "x-amz-sdk-checksum-algorithm": "SHA256",
        }}

    def upload(self, api):
        stream = io.BytesIO(self.body)
        stream.seek(0, 2)
        task_api.ensure_uploaded(api, "sample.gz", stream, len(self.body), self.digest)

    @patch("task_api.HTTPSConnection")
    def test_signed_put_separate_from_authenticated_prepare_and_complete(self, connect):
        responses = [Mock(status=200, read=lambda: json.dumps(self.grant()).encode()),
                     Mock(status=200), Mock(status=200, read=lambda: b'{"ready":true}')]
        conn = connect.return_value
        conn.getresponse.side_effect = responses
        self.upload(task_api.TaskAPI("secret", "https://report.example/api/tasks"))
        self.assertEqual([call.args[0] for call in connect.call_args_list],
                         ["report.example", "store.example", "report.example"])
        prepare, upload, complete = [call.args for call in conn.request.call_args_list]
        for request, action in [(prepare, "prepare-artifact"), (complete, "complete-artifact")]:
            self.assertEqual(request[:2], ("POST", "/api/tasks/" + action))
            self.assertEqual(request[3]["Authorization"], "Bearer secret")
        self.assertEqual(json.loads(complete[2]), {"sha256": self.digest})
        self.assertEqual(upload[:2], ("PUT", "/key?sign=private"))
        self.assertEqual(upload[2].read(), self.body)
        self.assertEqual(upload[3], self.grant()["headers"])
        self.assertEqual(conn.close.call_count, 3)

    @patch("task_api.time.sleep")
    @patch("task_api.HTTPSConnection")
    def test_lost_ack_and_concurrent_put_verify_before_reupload(self, connect, sleep):
        conn = connect.return_value
        api = Mock()
        conn.getresponse.side_effect = [TimeoutError("private"), Mock(status=412)]
        api.post.side_effect = [self.grant(), task_api.TaskAPIError("complete-artifact", 409),
                                self.grant(), {"ready": True}]
        self.upload(api)
        self.assertEqual([call.args[0] for call in api.post.call_args_list],
                         ["prepare-artifact", "complete-artifact"]*2)
        self.assertEqual(sleep.call_count, 1)
        api.post.side_effect = [{"ready": True}]
        self.upload(api)
        self.assertEqual(conn.request.call_count, 2)

    @patch("task_api.HTTPSConnection")
    def test_no_redirects_unsigned_headers_or_credentials(self, connect):
        api = Mock()
        for change in ({"url": "http://bad/key"}, {"url": "https://user:private@bad/key"},
                       {"headers": {**self.grant()["headers"], "Authorization": "private"}},
                       {"headers": {**self.grant()["headers"], "content-length": "7"}},
                       {"headers": {**self.grant()["headers"], "x-amz-checksum-sha256": "bad"}}):
            api.post.return_value = {**self.grant(), **change}
            with self.assertRaises(ValueError) as failure:
                self.upload(api)
            self.assertNotIn("private", str(failure.exception))
        connect.assert_not_called()
        api.post.return_value = self.grant()
        connect.return_value.getresponse.return_value.status = 307
        with self.assertRaises(task_api.TaskAPIError) as failure:
            self.upload(api)
        self.assertNotIn("private", str(failure.exception))
        self.assertEqual(connect.call_count, 1)
