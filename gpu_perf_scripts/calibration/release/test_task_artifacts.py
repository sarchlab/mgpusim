"""Offline checks for native calibration delivery."""
from contextlib import redirect_stdout
import hashlib
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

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


class UploadTest(unittest.TestCase):
    body = b"executable"
    digest = hashlib.sha256(body).hexdigest()

    def head(self):
        return Mock(status=200, getheader={"ETag": f'"{self.digest}"', "Content-Length": str(len(self.body))}.get)

    @patch("task_artifacts.time.sleep")
    @patch("task_artifacts.HTTPSConnection")
    def test_uncertain_put_rechecks_ownership_before_sending_more_bytes(self, connect, sleep):
        conn = connect.return_value
        conn.getresponse.side_effect = [
            Mock(status=404), TimeoutError("private"), Mock(status=429, getheader=lambda _: "14"), self.head()]
        artifacts.ensure_uploaded("private", self.digest, self.body)
        self.assertEqual([call.args[0] for call in conn.request.call_args_list], ["HEAD", "PUT", "HEAD", "HEAD"])
        self.assertEqual([call.args[0] for call in sleep.call_args_list], [2, 14])
        for call in connect.call_args_list:
            self.assertEqual(call.args, ("slaim.huscarl.space",))
        for call in conn.request.call_args_list:
            method, path, body, headers = call.args
            self.assertEqual(headers["Authorization"], "Bearer private")
            self.assertEqual(path, "/api/artifacts/" + self.digest)
            if method == "PUT":
                self.assertEqual(body, self.body)
                self.assertEqual(headers["Content-Type"], "application/octet-stream")
                self.assertEqual(headers["Content-Length"], str(len(body)))
            else:
                self.assertIsNone(body)

    @patch("task_artifacts.time.sleep")
    @patch("task_artifacts.HTTPSConnection")
    def test_reject_bad_receipts_redirects_and_quota_errors(self, connect, sleep):
        for status in (301, 401, 403, 413, 400):
            self.reject(connect, [Mock(status=status)])
        self.reject(connect, [Mock(status=200, getheader=lambda _: "wrong")])
        for digest, size in (("f"*64, len(self.body)), (self.digest, 1)):
            receipt = json.dumps(dict(sha256=digest, size=size)).encode()
            self.reject(connect, [Mock(status=404), Mock(status=201, read=lambda _: receipt)])
        sleep.assert_not_called()
        self.reject(connect, [Mock(status=503, getheader=lambda _: None)]*4)
        self.assertEqual(sleep.call_count, 3)

    def reject(self, connect, responses):
        conn = connect.return_value
        conn.reset_mock()
        conn.getresponse.side_effect = responses
        with self.assertRaises(SystemExit) as failure:
            artifacts.ensure_uploaded("private", self.digest, self.body)
        self.assertEqual(conn.close.call_count, len(responses))
        self.assertNotIn("private", str(failure.exception))

    @patch("task_artifacts.HTTPSConnection")
    def test_upload_emits_only_a_complete_verified_selection(self, connect):
        conn = connect.return_value
        with tempfile.TemporaryDirectory() as tmp, redirect_stdout(io.StringIO()), \
                patch.object(artifacts, "samples", return_value=["example"]), \
                patch.object(artifacts.slaim_artifacts, "build", return_value=self.body), \
                patch.dict(os.environ, {"GITHUB_SHA": "f"*40}, clear=True):
            root = Path(tmp) / "samples"
            args = ["task_artifacts.py", "build", "--device", "both", "--output", str(root)]
            with patch("sys.argv", args):
                artifacts.main()
                args[1] = "upload"
                published = root / "published.json"
                with self.assertRaises(SystemExit):
                    artifacts.main()
                os.environ["SLAIM_ARTIFACT_TOKEN"] = "private"
                receipt = json.dumps({"sha256": self.digest, "size": len(self.body)}).encode()
                conn.getresponse.side_effect = [Mock(status=404), Mock(status=201, read=lambda _: receipt),
                                                self.head(), self.head(), self.head()]
                artifacts.main()
                self.assertNotIn("SLAIM_ARTIFACT_TOKEN", os.environ)
                self.assertNotIn("private", published.read_text())
                manifest = json.loads(published.read_text())
                self.assertEqual(manifest["revision"], "f"*40)
                self.assertEqual(len(manifest["files"]), 4)
                for spec in manifest["files"].values():
                    self.assertEqual(spec, {"url": "https://slaim.huscarl.space/api/artifacts/" + self.digest,
                                            "sha256": self.digest})
                conn.getresponse.side_effect = [self.head(), Mock(status=413)]
                with self.assertRaises(SystemExit):
                    artifacts.upload("f"*40, ["example"], root, "private")
                self.assertFalse(published.exists())
                with self.assertRaises(ValueError):
                    artifacts.upload("f"*40, ["other"], root, "private")
                with self.assertRaises(ValueError):
                    artifacts.upload("e"*40, ["example"], root, "private")
                (root / "example-linux_arm64.gz").write_bytes(b"modified")
                with self.assertRaises(ValueError):
                    artifacts.upload("f"*40, ["example"], root, "private")
                self.assertFalse(published.exists())
