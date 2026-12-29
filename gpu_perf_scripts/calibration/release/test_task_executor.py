"""Offline checks for native SLAIM inputs, replay and result validation."""
import base64
import gzip
import hashlib
from http.client import IncompleteRead
import io
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import pool_plan
import sample_build
import task_executor as executor


SHA = "a"*40
KEY = "mgpusim-mi300x-preview-42"
SOURCE = b"source"


def archive(name, data):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as tar:
        item = tarfile.TarInfo(name)
        item.mode, item.size = 0o755, len(data)
        tar.addfile(item, io.BytesIO(data))
    return buffer.getvalue()


def inputs():
    script = b"""from pathlib import Path
import os, subprocess, sys
assert 'SLAIM_JOB_TOKEN' not in os.environ
assert 'SLAIM_ARTIFACT_TOKEN' not in os.environ
assert 'CALIBRATION_REPORT_CI_TOKEN' not in os.environ
assert os.environ['MGPU_SERIES'] == '0'
assert os.environ['MGPUSIM_LAB_WORKER'] == '1'
assert os.environ['PATH'].split(':')[0].endswith('/python/bin')
assert Path(sys.argv[-1]).name == 'example'
for name in ('source.tar.gz', 'runtime.tar.gz', 'sample.gz'):
    assert not (Path(sys.argv[-2]).parent / name).exists()
subprocess.run([sys.argv[-1], sys.argv[-2]], check=True)
"""
    data = {"stage.sh": base64.b64decode(executor.stage_file()["url"].split(",")[1]),
            "source.tar.gz": archive(f"mgpusim-{SHA}/gpu_perf_scripts/calibration/release/task_executor.py", script)}
    for target in executor.TARGETS:
        shim = f"#!/bin/sh\n# {target}\nexec {shlex.quote(sys.executable)} \"$@\"\n"
        data[f"runtime-{target}.tar.gz"] = archive("python/bin/python3", shim.encode())
        data[f"example-{target}.gz"] = gzip.compress(f'#!/bin/sh\necho {target} > "$1"\n'.encode())
    return data


def sample_work(data):
    files = {k: {"sha256": hashlib.sha256(v).hexdigest()} for k, v in data.items()}
    return executor.work(KEY, SHA, 0, 0, "f"*64, {"cores": 1, "memoryMb": 8192}, "example", files)


def source_response(data=SOURCE, *, chunked=False):
    response = io.BytesIO(data)
    response.chunked = chunked
    response.getheader = lambda name: None if chunked else str(len(SOURCE))
    return response


class SourceTest(unittest.TestCase):
    def test_pin_one_source_and_bootstrap(self):
        executor.input_files.cache_clear()
        self.addCleanup(executor.input_files.cache_clear)
        with patch.object(executor, "urlopen", return_value=source_response()) as download:
            files = executor.input_files(SHA)
            self.assertEqual(executor.input_files(SHA), files)
            self.assertEqual(files["source.tar.gz"]["sha256"], hashlib.sha256(SOURCE).hexdigest())
            self.assertEqual(files["stage.sh"]["sha256"], hashlib.sha256(inputs()["stage.sh"]).hexdigest())
            download.assert_called_once_with("https://codeload.github.com/sarchlab/mgpusim/tar.gz/" + SHA,
                                             timeout=120)
            with self.assertRaises(ValueError):
                executor.input_files("main")

    @patch("task_executor.time.sleep")
    @patch("task_executor.urlopen")
    def test_retry_source_from_scratch_and_never_cache_short_reads(self, download, sleep):
        executor.input_files.cache_clear()
        self.addCleanup(executor.input_files.cache_clear)
        download.side_effect = [TimeoutError(), IncompleteRead(b"partial"), source_response(SOURCE[:-1])]
        with self.assertRaisesRegex(OSError, "complete calibration source"):
            executor.input_files(SHA)
        download.side_effect = [source_response(SOURCE[:-1]), source_response(chunked=True)]
        files = executor.input_files(SHA)
        self.assertEqual(files["source.tar.gz"]["sha256"], hashlib.sha256(SOURCE).hexdigest())
        self.assertEqual(sleep.call_count, 3)
        self.assertEqual(download.call_count, 5)

    def launch(self, root, data, target, *, corrupt=None, link=False, large=False):
        run = sample_work(data)
        system, arch = target.split("_", 1)
        for name, path in run["inputs"].items():
            payload = data[path.format(os=system, arch=arch)]
            if name == corrupt:
                payload = b"corrupt"
            if link and name == "source.tar.gz":
                (root/name).symlink_to(root/"original")
            elif large and name != "stage.sh":
                # Stand in for a large local copy. A verified cache hit must
                # use the existing files and drop this copy before execution.
                with (root/name).open("wb") as f:
                    f.truncate(256 << 20)
            else:
                (root/name).write_bytes(payload)
        env = dict(run["env"], HOME=str(root), PATH=str(root)+os.pathsep+os.environ["PATH"],
                   SLAIM_OS=system, SLAIM_ARCH=arch,
                   SLAIM_JOB_TOKEN="private", SLAIM_ARTIFACT_TOKEN="private", CALIBRATION_REPORT_CI_TOKEN="private")
        return subprocess.run(["/bin/sh", "-c", run["command"]], cwd=root, env=env,
                              capture_output=True, text=True, timeout=15)

    def test_all_native_targets_without_host_go_or_python(self):
        data = inputs()
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for tool in ("go", "python3"):
                (root/tool).write_text("#!/bin/sh\nexit 71\n")
                (root/tool).chmod(0o700)
            for target in executor.TARGETS:
                with self.subTest(target=target):
                    for large in (False, True):
                        result = self.launch(root, data, target, large=large)
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertEqual((root/"result.json").read_text().strip(), target)
                        (root/"result.json").unlink()
                        self.assertFalse(any((root/n).exists() for n in sample_work(data)["inputs"]))

    def test_corrupt_or_incomplete_packages_never_run(self):
        data = inputs()
        for name in sample_work(data)["inputs"]:
            with self.subTest(name=name), TemporaryDirectory() as tmp:
                root = Path(tmp)
                self.assertNotEqual(self.launch(root, data, "linux_arm64", corrupt=name).returncode, 0)
                self.assertFalse((root/"result.json").exists())
                self.assertFalse(any((root/n).exists() for n in sample_work(data)["inputs"]))
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root/"original").write_bytes(data["source.tar.gz"])
            self.assertNotEqual(self.launch(root, data, "macos_arm64", link=True).returncode, 0)
            self.assertTrue((root/"source.tar.gz").is_symlink())
            self.assertEqual((root/"original").read_bytes(), data["source.tar.gz"])
            self.assertFalse((root/"result.json").exists())
        del data["example-macos_x86_64.gz"]
        with self.assertRaises(KeyError):
            sample_work(data)

    def test_no_compile_fallback_for_missing_or_wrong_sample(self):
        with TemporaryDirectory() as tmp, patch("subprocess.run") as run:
            for path in (Path(tmp)/"example", Path(sys.executable)):
                with self.assertRaises(ValueError):
                    sample_build.prepare(Path(tmp), None, "example", {}, 0, prebuilt=path)
            run.assert_not_called()

    def test_series_cache_and_configuration_fingerprint(self):
        case = dict(x=1, args=["-n=1"], launches=[["k", 1, 1, 1, 1, 1, 1, 2]])
        row = dict(benchmark="b", sample="s", parameters={}, cases=[case], kind="micro", axis="n")
        digest = next(pool_plan.tasks({0: row}))[3]
        env = dict(sample_work(inputs())["env"], MGPU_FINGERPRINT=digest)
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

    def test_interrupted_fixture_with_partial_env_is_rebuilt_once(self):
        case = dict(case=1, x=1, args=[], launches=[["k", 1, 1, 1, 1, 1, 1, 120]])
        row = dict(benchmark="b", sample="aiter_rope", parameters={}, cases=[case], kind="micro",
                   axis="n", device="mi355x", kernel_symbols={"k": "k"})
        with TemporaryDirectory() as tmp, patch.dict(os.environ, MGPU_SERIES="1"), \
                patch("task_executor.selected", return_value=(row, case)), \
                patch("sample_build.subprocess.run") as helper, patch("workflow.run_case") as run:
            cache = Path(tmp)
            binary = cache / row["sample"]
            binary.touch(mode=0o700)
            output = cache / "result.json"
            fixture = cache / "fixture-aiter_rope"

            def prepare(command, *, cwd, **kwargs):
                self.assertEqual(cwd, fixture)
                self.assertFalse((cwd / "env").exists())
                if helper.call_count == 1:
                    (cwd / "env").write_text("IMAGE=partial")
                    raise subprocess.CalledProcessError(1, command)
                (cwd / "env").write_text("IMAGE=complete")

            helper.side_effect = prepare
            run.return_value = dict(status="complete", launches=case["launches"])
            with self.assertRaises(subprocess.CalledProcessError):
                executor.execute(cache, output, binary)
            run.assert_not_called()
            self.assertFalse((fixture / ".ready").exists())
            for _ in range(2):
                executor.execute(cache, output, binary)
                self.assertTrue((fixture / ".ready").exists())
                self.assertEqual(run.call_args.kwargs["env"]["IMAGE"], "complete")
            self.assertEqual(helper.call_count, 2)

    def test_failure_prints_only_a_bounded_simulator_log_tail(self):
        def failure(binary, case, directory, *args, **kwargs):
            directory.mkdir()
            (directory / "stdout.log").write_text("first line\n" + "x\n"*80 + "last line\n")
            return dict(status="failed", reason="No usable dispatch trace")

        with TemporaryDirectory() as tmp, patch.dict(os.environ, MGPU_SERIES="1"), \
                patch("task_executor.selected", return_value=({"sample": "s"}, {})), \
                patch("sample_build.prepare", return_value=("s", {"SECRET": "private"})), \
                patch("workflow.run_case", side_effect=failure), patch("sys.stderr", io.StringIO()) as log:
            cache = Path(tmp)
            with self.assertRaisesRegex(ValueError, "No usable dispatch trace"):
                executor.execute(cache, cache/"result.json", cache/"s")
            self.assertNotIn("first line", log.getvalue())
            self.assertNotIn("private", log.getvalue())
            self.assertIn("last line", log.getvalue())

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
                executor.execute(cache, output, cache/"s")
            self.assertFalse(output.exists())
            run.return_value = dict(status="complete", launches=case["launches"])
            executor.execute(cache, output, cache/"s")
            self.assertEqual(json.loads(output.read_text()), {"values": [{"mgpusim": 120}, {"mgpusim": 110}]})
            self.assertFalse(run.call_args.kwargs["recover_prefix"])
            self.assertEqual(run.call_args.kwargs["device"], "mi355x")
