"""Offline SLAIM protocol checks and disposable-Postgres dispatcher tests."""
from argparse import ArgumentParser
from concurrent.futures import ThreadPoolExecutor
import base64
import gzip
import hashlib
import io
from http.client import IncompleteRead
import json
import os
from pathlib import Path
import signal
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import time
from threading import Event
import unittest
from unittest.mock import patch
from urllib.error import HTTPError, URLError
import uuid
import zlib

import psycopg

import lab_worker
import pool_db
import report_db
import slaim_api
import slaim_task
import slaim_artifacts
import slaim_batch
import slaim_upload
import slaim_worker as feeder
from test_pool import ADMIN, INGEST, example


def options(*extra):
    parser = ArgumentParser()
    lab_worker.arguments(parser)
    feeder.arguments(parser)
    return parser.parse_args(["--run-key", "mgpusim-mi300x-" + uuid.uuid4().hex, *extra])


def machine(**changes):
    return dict({"status": "ready", "os": "linux", "arch": "arm64", "draining": False, "labels": ["mgpusim"],
                 "capacity": {"cores": 8, "memoryMb": 16384}, "freeDiskMb": 10000,
                 "usedCores": 2, "scheduledMemoryMb": 4096}, **changes)


class ProtocolTest(unittest.TestCase):
    def test_capacity(self):
        args = options("--queue-depth", "2", "--sample-memory", "big=20000")
        samples = {"big", "small"}
        for unavailable in [[], [machine(status="error")], [machine(draining=True)],
                            [machine(arch="unknown")], [machine(os="windows")], [machine(freeDiskMb=10)]]:
            self.assertEqual(feeder.free_slots(unavailable, args, samples), (0, samples))
        nodes = [machine(os=system, arch=arch) for system in ("linux", "macos") for arch in ("arm64", "x86_64")]
        self.assertEqual(feeder.free_slots(nodes, args, samples), (12, {"big"}))
        self.assertEqual(feeder.free_slots([machine(usedCores=8)], args, samples), (0, {"big"}))
        args.label = "mgpusim"
        self.assertEqual(feeder.free_slots([machine(labels=[]), machine(os="macos")], args, samples), (3, {"big"}))

    def test_production_poll_interval(self):
        args = options("--poll-seconds", "5", "--slaim-url", "https://head.test")
        with self.assertRaisesRegex(ValueError, "30"):
            feeder.main(args)

    def test_remote_never_receives_private_credentials_or_reference(self):
        args = options("--sample-memory", "instruction_cost=8192")
        task = pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)
        series = dict(example(), device="mi355x")
        with patch.dict(os.environ, SLAIM_TOKEN="personal-secret", CALIBRATION_REPORT_DSN="private-dsn"):
            spec = slaim_batch.task_spec(args, {"SOURCE_SHA": "abc"}, [series], [task])
        for secret in ("personal-secret", "private-dsn", "launches", str(task.token)):
            self.assertNotIn(secret, json.dumps(spec))
        self.assertEqual(json.loads(zlib.decompress(base64.b64decode(spec["env"]["MGPUSIM_BATCH"])))[0]["device"], "mi355x")
        self.assertEqual(spec["resources"]["memoryMb"], 8192)
        subprocess.run(["sh", "-n"], input=spec["command"], text=True, check=True)

    def test_remote_command_packages_one_case_and_keeps_only_the_result(self):
        # Exercise the same shell, preparation and SQLite reader as a real node.
        # Replace only the expensive go build with a stub sample executable.
        args = options()
        task = pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            archive = home/"source.tar.gz"
            with tarfile.open(archive, "w:gz") as bundle:
                for script in Path(__file__).parent.glob("*.py"):
                    bundle.add(script, "gpu_perf_scripts/calibration/release/" + script.name)

            def start():
                with patch.dict(os.environ, SLAIM_TOKEN="personal"), \
                        patch("slaim_artifacts.source", return_value=archive.read_bytes()), \
                        patch.object(slaim_api.Client, "request", return_value={"id": 1}) as request:
                    _, digests = slaim_api.Client("https://head.test").start(args.run_key, "sha", args)
                return request.call_args_list[0].args[1]["inputs"], digests

            sample = """#!/usr/bin/env python3
import os, sys, sqlite3
assert 'SLAIM_JOB_TOKEN' not in os.environ
assert sys.argv[1:3] == ['-arch=cdna4','-gpu=mi355x']
assert sys.argv.count('-calibration-mode') == 1
assert '-mi300x-xcd-skew' not in sys.argv
with sqlite3.connect('timing.sqlite3') as db:
    db.execute('CREATE TABLE mgpusim_kernel_dispatches (Location, Kernel, GridX, GridY, GridZ, GroupX, GroupY, GroupZ, StartPS, EndPS, TaskID)')
    db.execute("INSERT INTO mgpusim_kernel_dispatches VALUES (0,'kernel',1,1,1,1,1,1,0,123000,1)")
"""
            (home/"go").write_text("""#!/bin/sh
set -eu
test -z "${SLAIM_JOB_TOKEN:-}"
test -z "${CALIBRATION_REPORT_DSN:-}"
test "$4" = "-tags=calibration"
cat > "$3" <<'PROGRAM'
""" + sample + """PROGRAM
chmod +x "$3"
""")
            (home/"go").chmod(0o700)
            (home/"tar").write_text(f'#!/bin/sh\n: > "$HOME/extracted"\nexec "{shutil.which("tar")}" "$@"\n')
            (home/"tar").chmod(0o700)

            def execute(system="linux", arch="arm64", *, corrupt=None, missing=None, **changes):
                env = dict(spec["env"], HOME=tmp, PATH=f"{tmp}:{Path(sys.executable).parent}:{os.environ['PATH']}",
                           SLAIM_JOB_TOKEN="job-only", SLAIM_OS=system, SLAIM_ARCH=arch)
                env.update(changes)
                env = {k: v for k, v in env.items() if v is not None}
                with tempfile.TemporaryDirectory(dir=home) as directory:
                    # Model job inheritance and SLAIM's substitution in upload paths only.
                    for name, path in (job_inputs | spec.get("inputs", {})).items():
                        if name != missing:
                            local = Path(directory)/name
                            shutil.copyfile(home/path.format(os=system, arch=arch), local)
                            if name == corrupt:
                                local.write_bytes(local.read_bytes() + b"tampered")
                    extracted = home/"extracted"
                    extracted.unlink(missing_ok=True)
                    cmd = subprocess.run(["sh", "-c", spec["command"]], env=env, cwd=directory,
                                         stderr=subprocess.PIPE)
                    self.assertEqual(extracted.exists(), cmd.returncode == 0, cmd.stderr)
                    self.assertEqual(os.listdir(directory), [] if cmd.returncode else ["result.json"])
                    cmd.check_returncode()
                    data = json.loads((Path(directory)/"result.json").read_bytes())
                    self.assertEqual(len(data["rows"]), len(tasks))
                    for row, lease in zip(data["rows"], tasks, strict=True):
                        result, state, _ = feeder.unpack(row, args.run_key, lease)
                        self.assertEqual(state, "complete")
                        self.assertEqual(result["launches"][0][-1], 123)

            tasks = [task]
            job_inputs, digests = start()
            spec = slaim_batch.task_spec(args, digests, [dict(example(), device="mi355x")], tasks)
            self.assertNotIn("inputs", spec)
            self.assertNotIn("curl", spec["command"])
            for changes in ({"SLAIM_OS": None}, {"SLAIM_ARCH": None}, {"SLAIM_OS": "windows"},
                            {"corrupt": "source.tar.gz"}, {"missing": "source.tar.gz"},
                            {"SOURCE_SHA": None}, {"SOURCE_SHA": "0"*63}, {"SOURCE_SHA": "z"*64}):
                with self.subTest(changes=changes), self.assertRaises(subprocess.CalledProcessError):
                    execute(**changes)
            for system in ("linux", "macos"):
                for arch in ("arm64", "x86_64"):
                    execute(system, arch)

            # Same shell in prebuilt mode. Mock the interpreter and executable.
            (home/"python/bin").mkdir(parents=True)
            shim = home/"python/bin/python3"
            (home/"go").write_text("#!/bin/sh\nexit 22\n")
            args.prebuilt_runtime = []
            args.macos_runtime = []
            for target in ("linux_arm64", "linux_x86_64", "macos_arm64", "macos_x86_64"):
                runtime = home/f"runtime-{target}.tar"
                system, arch = target.split("_", 1)
                (args.macos_runtime if system == "macos" else args.prebuilt_runtime).append(runtime)
                shim.write_text(f'#!/bin/sh\nset -e\ntest "$SLAIM_OS/$SLAIM_ARCH" = {system}/{arch}\n'
                                f'exec "{sys.executable}" "$@"\n')
                shim.chmod(0o700)
                with tarfile.open(home/"python.tar.gz", "w:gz") as file:
                    file.add(home/"python", "python")
                with tarfile.open(runtime, "w") as file:
                    file.add(home/"python.tar.gz", "python.tar.gz")
                binary = home/f"instruction_cost-{target}.gz"
                check = f'assert os.environ["SLAIM_OS"] + "_" + os.environ["SLAIM_ARCH"] == {target!r}\n'
                binary.write_bytes(gzip.compress((sample + check).encode()))
            tasks = [task, task._replace(series=1, token=uuid.uuid4())]
            job_inputs, digests = start()
            for target in slaim_artifacts.TARGETS:
                binary = home/f"instruction_cost-{target}.gz"
                digests[f"BIN_SHA_{target.upper()}"] = hashlib.sha256(binary.read_bytes()).hexdigest()
            spec = slaim_batch.task_spec(args, digests, [dict(example(), device="mi355x")]*2, tasks)

            # Restrict the tool path to exercise the macOS shasum fallback.
            for name in ("sh", "shasum", "chmod", "rm", "gzip", "mktemp"):
                (home/name).symlink_to(shutil.which(name))
            for arch in ("arm64", "x86_64"):
                execute("linux", arch)
                execute("macos", arch, PATH=tmp)
            for changes in ({"SLAIM_ARCH": "amd64"}, {"SLAIM_ARCH": "riscv64"}, {"SLAIM_OS": None},
                            {"BIN_SHA_LINUX_ARM64": ""}, {"TOOL_SHA_LINUX_ARM64": "0"*64},
                            {"system": "macos", "BIN_SHA_MACOS_ARM64": "", "PATH": tmp},
                            {"system": "macos", "TOOL_SHA_MACOS_ARM64": "0"*64, "PATH": tmp},
                            {"corrupt": "runtime.tar"}, {"corrupt": "sample.gz"}, {"missing": "sample.gz"}):
                with self.subTest(changes=changes), self.assertRaises(subprocess.CalledProcessError):
                    execute(**changes)
            self.assertFalse((home/".cache/mgpusim-slaim").exists())

    def test_reject_platform_selection_and_missing_runtimes_before_job_creation(self):
        with patch("sys.stderr", io.StringIO()):
            for flags in [("--architecture", "arm64"), ("--architecture", "x86_64"), ("--include-macos",),
                          ("--prebuilt-runtime", "arm.tar"), ("--macos-runtime", "mac.tar")]:
                with self.assertRaises(SystemExit):
                    options(*flags)
        self.assertEqual(slaim_artifacts.runtimes(options()), {})
        with tempfile.TemporaryDirectory() as tmp, patch("slaim_api.Client") as client:
            linux = ["--prebuilt-runtime", f"{tmp}/arm", f"{tmp}/x86"]
            macos = ["--macos-runtime", f"{tmp}/mac-arm", f"{tmp}/mac-x86"]
            for flags in (linux, macos):
                with self.assertRaisesRegex(ValueError, "both --prebuilt-runtime and --macos-runtime") as error:
                    feeder.main(options("--poll-seconds", "30", *flags))
                self.assertIn("Resume older jobs with the original dispatcher", str(error.exception))
            args = options("--poll-seconds", "30", *linux, *macos)
            arm, x86, mac_arm, mac_x86 = [*args.prebuilt_runtime, *args.macos_runtime]
            for archive in (arm, x86, mac_arm):
                archive.write_text(archive.name)
            with self.assertRaisesRegex(ValueError, "Missing or empty"):
                feeder.main(args)
            mac_x86.touch()
            with self.assertRaisesRegex(ValueError, "Missing or empty"):
                feeder.main(args)
            mac_x86.write_bytes(arm.read_bytes())
            with self.assertRaisesRegex(ValueError, "distinct"):
                feeder.main(args)
            client.assert_not_called()

    def test_capacity_and_job_spec(self):
        args = options()
        ready = machine(arch="arm64", labels=[])
        other = machine(arch="x86_64", labels=[])
        self.assertEqual(feeder.free_slots([ready, other], args, {"small"}), (6, set()))
        with patch.dict(os.environ, SLAIM_TOKEN="personal"), patch("slaim_artifacts.source", return_value=b"src"):
            api = slaim_api.Client("https://head.test")
            for priority in (0, 5):
                args.priority = priority
                with patch.object(api, "request", return_value={"id": 1}) as request:
                    api.start("run", "sha", args)
                spec = request.call_args_list[0].args[1]
                self.assertEqual(spec["constraints"], {})
                self.assertTrue(spec["hold"] and spec["open"])
                self.assertEqual(spec["inputs"], {"source.tar.gz": "source.tar.gz"})
                self.assertEqual(spec.get("priority"), priority or None)
                self.assertNotIn("personal", str(request.call_args_list))
            args.label = "trusted"
            args.upload_url = "https://10.0.0.1:8443"
            with patch.object(api, "request", return_value={"id": 2}) as request:
                api.start("run", "sha", args)
            self.assertEqual(request.call_args_list[0].args[1]["constraints"], dict(labels=["trusted"]))
            self.assertEqual(request.call_args_list[-2].args, ("jobs/2/inputs/probe", b"1"))
            self.assertEqual(request.call_args_list[-1].args, ("jobs/2/start", {}))

    def test_four_prebuilt_targets_replay_the_same_batch_after_lost_acknowledgement(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, SLAIM_TOKEN="personal"):
            runtimes = [Path(tmp)/name for name in ("linux_arm64", "linux_x86_64", "macos_arm64", "macos_x86_64")]
            for runtime in runtimes:
                runtime.write_text(runtime.name)
            args = options("--state-dir", tmp, "--prebuilt-runtime", *map(str, runtimes[:2]),
                           "--macos-runtime", *map(str, runtimes[2:]))
            api = slaim_api.Client("https://head.test")
            dispatcher = feeder.Dispatcher(args, api, [example()])
            dispatcher.revision = "sha"
            with patch("slaim_artifacts.source", return_value=b"src"), \
                    patch.object(api, "request", return_value={"id": 1}) as request:
                dispatcher.path, dispatcher.digest = api.start(args.run_key, "sha", args)
            job = request.call_args_list[0].args[1]
            self.assertEqual(job["constraints"], {})
            self.assertTrue(job["hold"] and job["open"])
            self.assertEqual(job["inputs"], {"source.tar.gz": "source.tar.gz", "runtime.tar": "runtime-{os}_{arch}.tar"})
            self.assertEqual([call.args for call in request.call_args_list[1:]], [
                ("jobs/1/inputs/source.tar.gz", b"src"),
                *((f"jobs/1/inputs/runtime-{r.name}.tar", r.read_bytes()) for r in runtimes),
                ("jobs/1/start", {}),
            ])
            dispatcher.pending = [[pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)] for _ in range(2)]
            dispatcher.save()

            def compile_sample(cmd, env, **kwargs):
                self.assertNotIn("SLAIM_TOKEN", env)
                cmd[cmd.index("-o")+1].write_text(f"{env['GOOS']}/{env['GOARCH']}")

            with patch("subprocess.check_output", side_effect=["sha", b""]*4), \
                    patch("subprocess.run", side_effect=compile_sample), \
                    patch.object(api, "request", side_effect=[{}, {}, {}, {}, URLError("lost")]) as request, \
                    self.assertRaises(URLError):
                dispatcher.submit()
            *uploads, post = [call.args for call in request.call_args_list]
            self.assertEqual(post[0], "jobs/1/tasks")
            for spec in post[1]["tasks"]:
                self.assertEqual(spec["inputs"], {"sample.gz": "instruction_cost-{os}_{arch}.gz"})
            self.assertEqual([gzip.decompress(payload) for _, payload in uploads],
                             [b"linux/arm64", b"linux/amd64", b"darwin/arm64", b"darwin/amd64"])
            for runtime, (path, payload) in zip(runtimes, uploads, strict=True):
                suffix = runtime.name.upper()
                self.assertEqual(path, f"jobs/1/inputs/instruction_cost-{runtime.name}.gz")
                for spec in post[1]["tasks"]:
                    env = spec["env"]
                    self.assertEqual(env["TOOL_SHA_"+suffix], hashlib.sha256(runtime.read_bytes()).hexdigest())
                    self.assertEqual(env["BIN_SHA_"+suffix], hashlib.sha256(payload).hexdigest())
            self.assertNotIn("personal", str(post))
            resumed = feeder.Dispatcher(args, api, [example()])
            resumed.revision = "sha"
            with patch.object(api, "request", side_effect=[{"name": args.run_key},
                                                          {"batch": {"firstIndex": 0, "count": 2}}]) as request:
                resumed.restore()
                resumed.submit()
            self.assertEqual(request.call_args_list[-1].args, post)
            self.assertEqual(resumed.active, dict(enumerate(dispatcher.pending)))

            with patch.multiple(args, prebuilt_runtime=None, macos_runtime=None), \
                    self.assertRaisesRegex(ValueError, "delivery mode"):
                resumed.restore()
            with patch.object(args, "label", "new"), self.assertRaisesRegex(ValueError, "worker label"):
                resumed.restore()
            runtimes[-1].write_bytes(b"changed")
            with self.assertRaisesRegex(ValueError, "runtime archives"):
                resumed.restore()
            runtimes[-1].write_text(runtimes[-1].name)
            data = json.loads(resumed.journal.read_text())
            del data["binaries"]["instruction_cost"]["BIN_SHA_LINUX_ARM64"]
            resumed.journal.write_text(json.dumps(data))
            with self.assertRaisesRegex(ValueError, "executable digests"):
                resumed.restore()

    def test_refuse_legacy_journals_without_touching_pool_or_job(self):
        with tempfile.TemporaryDirectory() as tmp:
            args = options("--state-dir", tmp, "--poll-seconds", "30")
            api = FakeAPI(args.run_key)
            dispatcher = feeder.Dispatcher(args, api, [example()])
            dispatcher.revision = "sha"
            dispatcher.path, dispatcher.digest = api.start()
            dispatcher.pending = [[pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)]]
            dispatcher.save()
            data = json.loads(dispatcher.journal.read_text())
            self.assertEqual(data.pop("layout"), "native-inputs-v1")
            for layout in ({}, {"layout": "mixed-linux-v1"}, {"layout": "linux-macos-v1"},
                           {"layout": "linux-macos-v2"}):
                legacy = json.dumps(dict(data, **layout))
                dispatcher.journal.write_text(legacy)
                with patch("slaim_api.Client", return_value=api), patch.object(api, "request") as request, \
                        patch("workflow.pool_reference", return_value=dict(series=[example()])), \
                        patch("report_db.transaction") as transaction:
                    with self.assertRaisesRegex(ValueError, "original dispatcher"):
                        feeder.main(args)
                    with self.assertRaisesRegex(ValueError, "original dispatcher"):
                        dispatcher.run("sha")
                    request.assert_not_called()
                    transaction.assert_not_called()
                self.assertEqual(dispatcher.journal.read_text(), legacy)

    def test_prebuilt_archive_includes_fixture_catalogs_without_reference_data(self):
        args = options("--prebuilt-runtime", "arm.tar", "x86.tar", "--macos-runtime", "mac-arm.tar", "mac-x86.tar")
        data = slaim_artifacts.source("HEAD", args)
        root = slaim_artifacts.ROOT
        scripts = "gpu_perf_scripts/calibration/release/"
        hip = "amd/benchmarks/hipblaslt/"
        aiter = [str(f.relative_to(root)) for f in (root/"amd/benchmarks/aiter").glob("*/kernels.json")]
        self.assertTrue(aiter)
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as bundle:
            files = {p.name for p in bundle if p.isfile()}
            for name in (*aiter, hip+"extract.py", hip+"solutions.json.gz",
                         scripts+"pool_fixture.sh", scripts+"prepare_gfx942.py",
                         scripts+"prepare_tier5.py", scripts+"slaim_task.py"):
                self.assertIn(name, files)
            for name in (*aiter, hip+"solutions.json.gz"):
                self.assertEqual(bundle.extractfile(name).read(), (root/name).read_bytes())
            artifacts = {scripts+p.name for p in slaim_artifacts.wave_reference.FILES}
            self.assertTrue(artifacts <= files)
            self.assertTrue(all(name.endswith((".py", ".sh")) for name in files - artifacts
                                if name.startswith(scripts)))
            self.assertEqual({name for name in files if name.endswith(".hsaco")},
                             set(slaim_artifacts.wave_reference.embedded_files()))
            self.assertFalse(any(name.endswith((".go", ".sqlite3")) for name in files))

    def test_different_release_requires_identical_inputs(self):
        with tempfile.TemporaryDirectory() as tmp, patch("subprocess.check_output", return_value=b""):
            args = options("--simulation-root", tmp)
            with self.assertRaisesRegex(ValueError, "prebuilt"):
                slaim_artifacts.checkout(args)
            args.prebuilt_runtime = [Path(tmp)/"arm.tar", Path(tmp)/"x86.tar"]
            args.macos_runtime = [Path(tmp)/"mac-arm.tar", Path(tmp)/"mac-x86.tar"]
            ref = slaim_artifacts.workflow.REFERENCES[0]
            changed = Path(tmp)/ref.relative_to(slaim_artifacts.ROOT)
            changed.parent.mkdir(parents=True)
            changed.write_bytes(b"different")
            with self.assertRaisesRegex(ValueError, "Reference mismatch"):
                slaim_artifacts.checkout(args)
            changed.unlink()
            for item in [*slaim_artifacts.workflow.REFERENCES, *slaim_artifacts.wave_reference.FILES]:
                (Path(tmp)/item.relative_to(slaim_artifacts.ROOT)).symlink_to(item)
            for item in (*slaim_artifacts.wave_reference.embedded_files(),
                         "gpu_perf_scripts/calibration/release/mi300x-tier5.json.gz",
                         "gpu_perf_scripts/calibration/release/prepare_gfx942.py",
                         "amd/benchmarks/hipblaslt/extract.py",
                         "amd/benchmarks/hipblaslt/solutions.json.gz"):
                dest = Path(tmp)/item
                dest.parent.mkdir(parents=True, exist_ok=True)
                dest.write_bytes(b"different")
                with self.assertRaisesRegex(ValueError, item):
                    slaim_artifacts.checkout(args)
                dest.unlink()
                dest.symlink_to(slaim_artifacts.ROOT/item)
            with self.assertRaisesRegex(ValueError, "aiter/"):
                slaim_artifacts.checkout(args)

            # Matching catalogs alone cannot guarantee support for the worker flags.
            root = Path(tmp).resolve()
            (root/"amd/benchmarks/aiter").symlink_to(slaim_artifacts.ROOT/"amd/benchmarks/aiter")
            flags = root/"amd/samples/sample/flag.go"
            flags.parent.mkdir(parents=True)
            ref = Path("gpu_perf_scripts/calibration/mi355x/reference.json.gz")
            (root/ref).parent.mkdir(parents=True)
            (root/ref).symlink_to(slaim_artifacts.ROOT/ref)
            for device in ("mi300x", "mi355x"):
                with self.subTest(device=device), patch.object(args, "run_key", f"mgpusim-{device}-release"):
                    flags.write_text('var skew = flag.Bool("mi300x-xcd-skew", false, "old")\n'
                                     '// var mode = flag.Bool("calibration-mode", false, "new")')
                    with self.assertRaisesRegex(ValueError, "calibration-mode.*original dispatcher"):
                        slaim_artifacts.checkout(args)
                    flags.write_bytes((slaim_artifacts.ROOT/"amd/samples/sample/flag.go").read_bytes())
                    self.assertEqual(slaim_artifacts.checkout(args), root)

    def test_pack_uses_history_and_preserves_ready_order(self):
        args = options("--batch-size", "3")
        series = [example() for _ in range(9)]
        series[1]["sample"] = "other"
        tasks = [pool_db.Task(i, 0, 0, uuid.uuid4(), None, 86400, True, estimate)
                 for i, estimate in enumerate([200, 2, 400, 1, 2, 3, 4, None, 610])]
        groups = slaim_batch.pack(args, series, tasks, 8)
        self.assertEqual([[t.series for t in g] for g in groups],
                         [[0, 2], [1], [3, 4, 5], [6], [7], [8]])
        self.assertEqual(slaim_batch.pack(args, series, tasks, 1), [[tasks[0], tasks[2]]])

    def test_bad_upload_pem_fails_before_dispatch(self):
        with tempfile.TemporaryDirectory() as tmp:
            pem = Path(tmp)/"bundle.pem"
            pem.write_text("-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n"
                           "-----BEGIN PRIVATE KEY-----\nAA==\n-----END PRIVATE KEY-----\n")
            args = options("--state-dir", tmp, "--upload-url", "https://127.0.0.1:12345",
                           "--upload-cert", str(pem), "--upload-key", str(pem))
            d = feeder.Dispatcher(args, FakeAPI(args.run_key), [example()])
            with patch.object(d, "tick") as tick, self.assertRaisesRegex(ValueError, "one public"):
                d.run("sha")
            tick.assert_not_called()

    def test_live_tls_upload_is_job_scoped_and_idempotent(self):
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            cert, key = folder/"cert.pem", folder/"key.pem"
            subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                            "-subj", "/CN=local", "-addext", "subjectAltName=IP:127.0.0.1",
                            "-keyout", key, "-out", cert], stderr=subprocess.PIPE, check=True)
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                url = f"https://127.0.0.1:{sock.getsockname()[1]}"
            args = options("--state-dir", tmp, "--upload-url", url,
                           "--upload-cert", str(cert), "--upload-key", str(key))
            job_token = "slaim_job_" + "d"*32
            api = unittest.mock.Mock()
            api.probe.side_effect = lambda job, header: (job == "jobs/1" and header == "Bearer " + job_token)
            inbox = slaim_upload.Inbox(args, api)
            inbox.job = "jobs/1"
            batch = "a"*64
            inbox.expected.add(batch)
            def upload(token, scope=batch, value=1):
                body = json.dumps(dict(batch=scope, rows=[value])).encode()
                return slaim_task.upload(url, cert.read_text(), token, scope, body)
            with inbox.listen(), patch("slaim_task.time.sleep"):
                self.assertFalse(upload("slaim_pat_" + "d"*32))
                self.assertFalse(upload("slaim_job_" + "f"*32))
                self.assertFalse(upload(job_token, "b"*64))
                self.assertFalse(inbox.file(batch).exists())
                self.assertTrue(upload(job_token))
                self.assertTrue(upload(job_token))
                self.assertFalse(upload(job_token, value=2))
                self.assertEqual(json.loads(inbox.file(batch).read_bytes())["rows"], [1])
                self.assertEqual(inbox.file(batch).stat().st_mode & 0o777, 0o600)

    def test_interrupt_sends_confirmed_prefix_without_sharing_job_token(self):
        cases = [dict(sample="empty", series=i, index=1, budget=86400,
                      device="mi300x", args=[]) for i in range(3)]
        with tempfile.TemporaryDirectory() as tmp, patch.dict(
                os.environ, SLAIM_JOB_TOKEN="job", UPLOAD_URL="https://local", UPLOAD_CERT="cert"):
            folder = Path(tmp)
            output = folder/"result.json"
            done = dict(status="complete", launches=[["kernel", 1, 1, 1, 1, 1, 1, 123]])
            with patch("pool_worker.prepare", return_value=(folder/"sample", {})), \
                    patch("workflow.run_case", side_effect=[done, InterruptedError()]) as run, \
                    patch("slaim_task.upload") as upload, self.assertRaises(InterruptedError):
                slaim_task.execute(folder, "key", "batch", cases, 600, output)
            self.assertNotIn("SLAIM_JOB_TOKEN", os.environ)
            self.assertEqual([c.args[3] for c in run.call_args_list], [86400, 86400])
            self.assertNotEqual(run.call_args_list[0].args[2], run.call_args_list[1].args[2])
            self.assertEqual(upload.call_args.args[-1], output.read_bytes())
            self.assertEqual(len(json.loads(output.read_bytes())["rows"]), 1)

    def test_timeout_and_identity(self):
        task = pool_db.Task(1, 0, 2, uuid.uuid4(), None, 86400, True)
        payload = dict(run="run", series=1, index=2, seconds=86400,
                       result={"status": "timeout", "launches": ["partial"]})
        result, outcome, _ = feeder.unpack(payload, "run", task)
        self.assertEqual((result["status"], outcome), ("failed", "timeout"))
        self.assertNotIn("launches", result)
        for bad in [dict(run="other"), dict(index=1), dict(seconds=15), dict(seconds=float("nan"))]:
            with self.assertRaises(ValueError):
                feeder.unpack(dict(payload, **bad), "run", task)

    def test_malformed_result_is_not_a_simulation_outcome(self):
        task = pool_db.Task(1, 0, 2, uuid.uuid4(), None, 86400, True)
        for result in [dict(status="failed"), dict(status="complete"),
                       dict(status="complete", launches=[[]]),
                       dict(status="complete", launches=[["kernel", 1, 1, 1, 1, 1, 1, "bad"]])]:
            with self.subTest(result=result), self.assertRaises(ValueError):
                feeder.unpack(dict(run="run", series=1, index=2, seconds=10, result=result),
                              "run", task)

    def test_interrupted_simulator_fails_the_remote_task(self):
        case = dict(sample="test", args=["-c", "import os; os.kill(os.getpid(), 9)"], device="mi300x")
        with tempfile.TemporaryDirectory() as tmp, \
                patch("pool_worker.prepare", return_value=(Path(sys.executable), {})), \
                patch("workflow.COMMON", []), self.assertRaises(subprocess.CalledProcessError) as error:
            slaim_task.run(Path(tmp), "run", dict(case, series=1, index=0, budget=30))
        self.assertEqual(error.exception.returncode, -9)

    def test_transport_errors_can_be_retried_by_the_controller(self):
        with patch.dict(os.environ, SLAIM_TOKEN="local"):
            api = slaim_api.Client("https://head.test")
        for error in [TimeoutError(), IncompleteRead(b"")]:
            with patch.object(api.http, "open", side_effect=error), self.assertRaises(URLError):
                api.request("machines", retry=False)

    def test_temporary_heartbeat_failure_keeps_renewing(self):
        args = options()
        d = feeder.Dispatcher(args, FakeAPI(args.run_key), [example()])
        d.active[0] = [pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)]
        failures = [psycopg.OperationalError(), TimeoutError(), {d.active[0][0].token}]
        with patch.object(d.stop, "wait", side_effect=[False, False, False, True]), \
                patch("slaim_worker.transaction", side_effect=failures) as renew:
            d.heartbeat()
        self.assertEqual(renew.call_count, 3)
        self.assertFalse(d.stop.is_set())

    def test_fatal_heartbeat_and_tick_errors_propagate(self):
        args = options()
        d = feeder.Dispatcher(args, FakeAPI(args.run_key), [example()])
        d.active[0] = [pool_db.Task(0, 0, 1, uuid.uuid4(), None, 86400, True)]
        with patch("slaim_worker.Thread") as thread, patch.object(d.stop, "wait", return_value=False), \
                patch("slaim_worker.transaction", side_effect=psycopg.ProgrammingError()):
            thread.return_value.start.side_effect = d.heartbeat
            with self.assertRaises(psycopg.ProgrammingError):
                d.run("sha")
        for error in (InterruptedError(), psycopg.ProgrammingError()):
            d = feeder.Dispatcher(args, FakeAPI(args.run_key), [example()])
            with patch.object(d, "tick", side_effect=error), self.assertRaises(type(error)):
                d.run("sha")

    def test_sparse_poll_and_insecure_url(self):
        with self.assertRaises(ValueError):
            slaim_api.Client("http://remote.test")
        with patch.dict(os.environ, SLAIM_TOKEN="local"):
            api = slaim_api.Client("https://head.test")
        with patch.object(api, "request", side_effect=[[{"idx": 4}], [{"idx": 10500}]]) as req:
            self.assertEqual(set(api.tasks("jobs/1", {4: 1, 10500: 2})), {4, 10500})
        self.assertEqual([call.args[0] for call in req.call_args_list],
                         ["jobs/1/tasks?offset=4&limit=1", "jobs/1/tasks?offset=10500&limit=1"])


class FakeAPI:
    base = "https://head.test/api/"

    def __init__(self, key):
        self.key = key
        self.batches = {}
        self.rows = []
        self.ready = [machine()]
        self.end = None
        self.accepting = True
        self.agent = dict(enabled=True, failing=None)
        self.job = {}

    def start(self, *args):
        return "jobs/1", {"SOURCE_SHA": hashlib.sha256(b"src").hexdigest()}

    def request(self, path, data=None, *, retry=True):
        if path == "agent/status":
            if self.agent is None:
                raise HTTPError(path, 404, "legacy head", {}, None)
            return self.agent
        if path == "machines":
            return self.ready
        if path == "jobs/1":
            return dict(acceptsTasks=self.accepting, cancelled=False, name=self.key, **self.job)
        if path == "jobs/1/tasks":
            if data["batchId"] not in self.batches:
                if not self.accepting:
                    with HTTPError(path, 409, "closed", {}, None) as error:
                        raise error
                self.batches[data["batchId"]] = dict(firstIndex=len(self.rows), count=len(data["tasks"]))
                for _ in data["tasks"]:
                    self.rows.append(dict(state="pending", id=len(self.rows)+1))
            return {"batch": self.batches[data["batchId"]]}
        if path in ("jobs/1/cancel", "jobs/1/close"):
            self.end = path
            return {}
        if path.startswith("tasks/"):
            row = self.rows[int(path.split("/")[1])-1]
            if path.endswith("/cancel"):
                row["state"] = "cancelled"
                return dict(row)
            if isinstance(row["output"], Exception):
                raise row["output"]
            return row["output"]
        raise AssertionError(path)

    def tasks(self, path, active):
        return {i: dict(self.rows[i]) for i in active}


@unittest.skipUnless(INGEST and ADMIN, "needs disposable report database with pool.sql")
class DispatcherTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.args = options("--max-in-flight", "2", "--state-dir", tmp.name)
        self.key = self.args.run_key
        self.api = FakeAPI(self.key)
        self.series = [example(i) for i in range(1, 4)]
        self.db = psycopg.connect(ADMIN, autocommit=True)
        self.addCleanup(self.db.close)
        patcher = patch.dict(os.environ, CALIBRATION_REPORT_DSN=INGEST)
        patcher.start()
        self.addCleanup(patcher.stop)
        report_db.transaction(lambda db: pool_db.seed(
            db, self.key, dict(enumerate(self.series)), "test", "sha", 1))
        self.args.batch_size = 1
        self.d = self.dispatcher()

    def dispatcher(self):
        d = feeder.Dispatcher(self.args, self.api, self.series)
        d.revision = "sha"
        return d

    def leases(self):
        return self.db.execute("SELECT count(lease) FROM mi300x.task WHERE run_key=%s",
                               (self.key,)).fetchone()[0]

    def succeed(self, idx):
        group = self.d.active[idx]
        rows = [dict(run=self.key, series=t.series, index=t.index, seconds=20,
                     result=dict(status="complete", launches=[["kernel", 1, 1, 1, 1, 1, 1, 123]]))
                for t in group]
        self.api.rows[idx].update(state="succeeded",
                                  output=dict(batch=slaim_upload.identity(group), rows=rows))

    def batch(self):
        self.args.batch_size = self.args.max_in_flight = 3
        self.api.ready = [machine(usedCores=7)]
        self.db.execute("UPDATE mi300x.task SET estimate=100 WHERE run_key=%s", (self.key,))
        self.d.tick()
        self.assertEqual(len(self.d.active[0]), 3)
        self.succeed(0)
        self.api.accepting = False
        return self.d.active[0]

    def outcomes(self):
        return dict((s, (state, attempts)) for s, state, attempts in self.db.execute(
            "SELECT series,outcome,attempts FROM mi300x.task WHERE run_key=%s AND position=0",
            (self.key,)))

    def test_direct_batch_resumes_without_slaim_file_download(self):
        group = self.batch()
        batch = slaim_upload.identity(group)
        file = self.d.inbox.file(batch)
        file.write_text(json.dumps(self.api.rows[0].pop("output")))
        self.d = self.dispatcher()
        self.d.restore()
        self.assertFalse(self.d.tick())
        self.assertFalse(file.exists())
        self.assertEqual(list(self.outcomes().values()), [("complete", 1)]*3)
        self.assertEqual(self.db.execute("SELECT count(*) FROM mi300x.task WHERE run_key=%s "
                                         "AND position=1 AND ready_at IS NOT NULL", (self.key,)).fetchone()[0], 3)
        self.d.cleanup()

    def test_failed_batch_confirms_prefix_and_refunds_unstarted_work(self):
        group = self.batch()
        self.api.rows[0]["state"] = "failed"
        del self.api.rows[0]["output"]["rows"][1:]
        self.assertFalse(self.d.tick())
        states = self.outcomes()
        self.assertEqual([states[t.series] for t in group],
                         [("complete", 1), (None, 1), (None, 0)])
        self.assertEqual(self.leases(), 0)
        self.d.cleanup()

    def test_missing_input_stops_without_spending_attempts_and_keeps_other_results(self):
        self.args.max_in_flight = 3
        self.args.collectors = 1
        self.d.tick()
        failed = self.d.active[0][0]
        finished = [self.d.active[i][0] for i in (1, 2)]
        self.api.rows[0].update(state="failed", exitCode=None, machine=None, startedAt=None,
                                errorLine="no input file source.tar.gz was uploaded for the job")
        self.succeed(1)
        self.succeed(2)

        # Hold the only collector until the dispatcher waits for its result
        # or cancels the queued second result. Neither path relies on timing.
        entered, release = Event(), Event()
        with ThreadPoolExecutor(1) as executor:
            submit = executor.submit

            def queue(fn, idx, *args):
                if idx == 1:
                    def blocked():
                        entered.set()
                        self.assertTrue(release.wait(5))
                        return fn(idx, *args)
                    first = submit(blocked)
                    self.assertTrue(entered.wait(2))
                    result = first.result
                    def drain():
                        release.set()
                        return result()
                    first.result = drain
                    return first
                second = submit(fn, idx, *args)
                self.assertFalse(second.running())
                second.add_done_callback(lambda _: release.set())
                return second

            with patch("slaim_worker.ThreadPoolExecutor", return_value=executor), \
                    patch.object(executor, "submit", side_effect=queue), \
                    patch("pool_db.claim_batch", side_effect=AssertionError("reclaimed missing input")), \
                    self.assertRaisesRegex(RuntimeError, "task 1 failed before start.*source.tar.gz"):
                self.d.run("sha")
        self.assertEqual(self.api.end, "jobs/1/cancel")
        self.assertEqual(self.leases(), 0)
        outcomes = self.outcomes()
        self.assertEqual(outcomes[failed.series], (None, 0))
        self.assertEqual([outcomes[t.series] for t in finished], [("complete", 1)]*2)

    def test_transferring_and_requeued_tasks_keep_their_leases(self):
        self.d.tick()
        for state in ("running", "queued", "pending"):
            self.api.rows[0].update(state=state, exitCode=None, startedAt=None)
            self.assertTrue(self.d.tick())
            self.assertEqual(self.leases(), 2)
            self.assertEqual(len(self.api.rows), 2)
        self.d.cleanup()

    def test_nonzero_exit_with_no_file_costs_one_attempt(self):
        self.d.tick()
        self.api.accepting = False
        task = self.d.active[0][0]
        error = HTTPError("node", 404, "no result", {}, None)
        self.addCleanup(error.close)
        self.api.rows[0].update(state="failed", exitCode=1, output=error)
        self.assertTrue(self.d.tick())
        self.assertEqual(self.outcomes()[task.series], (None, 1))
        self.d.cleanup()

    def test_stopped_at_target_refunds_entire_tail(self):
        group = self.batch()
        del self.api.rows[0]["output"]["rows"][1:]
        self.assertFalse(self.d.tick())
        states = self.outcomes()
        self.assertEqual([states[t.series] for t in group],
                         [("complete", 1), (None, 0), (None, 0)])
        self.d.cleanup()

    def test_duplicate_cannot_advance_a_different_series(self):
        group = self.batch()
        rows = self.api.rows[0]["output"]["rows"]
        rows[1] = rows[0]
        self.assertFalse(self.d.tick())
        states = self.outcomes()
        self.assertEqual([states[t.series] for t in group],
                         [("complete", 1), (None, 1), (None, 0)])
        self.d.cleanup()

    def test_batch_fences_stale_leases_and_survives_lost_commit_reply(self):
        group = self.batch()
        self.db.execute("UPDATE mi300x.task SET lease=now() WHERE run_key=%s AND token=%s",
                        (self.key, group[1].token))
        replacement = pool_db.claim(self.key, 86400, lab=True)
        self.assertEqual(replacement.series, group[1].series)
        with patch.object(self.d, "forget", side_effect=OSError("lost response")), self.assertRaises(OSError):
            self.d.tick()
        self.d = self.dispatcher()
        self.d.restore()
        self.assertFalse(self.d.tick())
        states = self.outcomes()
        self.assertEqual([states[t.series] for t in group],
                         [("complete", 1), (None, 2), ("complete", 1)])
        self.assertEqual(self.leases(), 1)
        self.d.cleanup()

    def test_few_remaining_points_use_spare_slots(self):
        self.args.batch_size = self.args.max_in_flight = 3
        self.db.execute("UPDATE mi300x.task SET estimate=150 WHERE run_key=%s", (self.key,))
        self.d.tick()
        self.assertEqual(len(self.d.active), 3)
        self.d.cleanup()

    def test_lease_cap_does_not_split_tiny_batches(self):
        self.args.batch_size = self.args.max_in_flight = 3
        self.db.execute("UPDATE mi300x.task SET estimate=10 WHERE run_key=%s", (self.key,))
        self.d.tick()
        self.assertEqual(len(self.d.active[0]), 3)
        self.d.cleanup()

    def test_failed_build_releases_leases_without_spending_attempts(self):
        self.args.prebuilt_runtime = [Path("arm.tar"), Path("x86.tar")]
        self.args.macos_runtime = [Path("mac-arm.tar"), Path("mac-x86.tar")]
        with patch("slaim_artifacts.build", side_effect=OSError("disk full")), self.assertRaises(OSError):
            self.d.run("sha")
        self.assertEqual(self.api.end, "jobs/1/cancel")
        self.assertEqual(self.leases(), 0)
        self.assertEqual(list(self.outcomes().values()), [(None, 0)]*3)

    def test_slow_download_does_not_prevent_refill(self):
        self.d.tick()
        self.succeed(0)
        self.api.rows[1]["state"] = "queued"
        self.args.max_in_flight = 3
        entered, release = Event(), Event()
        request = self.api.request

        def blocking(path, *args, **kwargs):
            if path.startswith("tasks/1/files"):
                entered.set()
                release.wait(10)
            return request(path, *args, **kwargs)

        with patch.object(self.api, "request", side_effect=blocking), ThreadPoolExecutor(2) as executor:
            self.d.executor = executor
            try:
                self.assertTrue(self.d.tick())
                self.assertTrue(entered.wait(2))
                self.assertEqual(len(self.api.rows), 3)
            finally:
                release.set()
        self.d.cleanup()

    def test_refill_drain_and_resume(self):
        self.api.ready = []
        self.assertTrue(self.d.tick())
        self.assertEqual(self.leases(), 0)
        self.api.ready = [machine()]
        self.assertTrue(self.d.tick())
        self.assertEqual(self.leases(), 2)
        self.d = self.dispatcher()
        self.d.restore()
        self.assertEqual(self.d.journal.stat().st_mode & 0o777, 0o600)
        self.assertTrue(self.d.tick())
        self.assertEqual(len(self.api.rows), 2)
        for _ in range(6):
            self.assertLessEqual(self.leases(), 2)
            self.succeed(min(self.d.active))
            active = self.d.tick()
        self.assertFalse(active)
        self.d.cleanup()
        self.assertEqual(self.leases(), 0)
        self.assertEqual(self.api.end, "jobs/1/close")
        self.assertEqual(self.db.execute("SELECT count(*) FROM mi300x.task WHERE run_key=%s "
                                         "AND outcome='complete'", (self.key,)).fetchone()[0], 6)

    def test_ambiguous_post_replays_same_batch(self):
        with patch.object(self.d, "save") as save:
            original = feeder.Dispatcher.save
            def crash_after_post():
                if self.api.rows:
                    raise OSError("crash")
                original(self.d)
            save.side_effect = crash_after_post
            with self.assertRaises(OSError):
                self.d.tick()
        self.d = self.dispatcher()
        self.d.restore()
        self.assertEqual(len(self.d.pending), 2)
        self.d.tick()
        self.assertEqual(len(self.api.rows), 2)
        self.d.cleanup()
        self.assertEqual(self.api.end, "jobs/1/cancel")
        self.assertEqual(self.leases(), 0)
        self.assertEqual(self.db.execute("SELECT sum(attempts) FROM mi300x.task WHERE run_key=%s",
                                         (self.key,)).fetchone()[0], 0)

    def test_lost_lease_cannot_consume_other_workers_result(self):
        self.d.tick()
        old = self.d.active[0][0]
        self.db.execute("UPDATE mi300x.task SET lease=now() WHERE run_key=%s AND token=%s",
                        (self.key, old.token))
        other = pool_db.claim_batch(self.key, 86400, 5, lab=True)
        self.assertIn(old.series, {t.series for t in other})
        self.d.tick()
        self.assertEqual(self.api.rows[0]["state"], "cancelled")
        self.assertIn(1, self.d.active)
        self.d.cleanup()
        self.assertEqual(self.leases(), len(other))

    def test_cancel_assigned_with_no_file_refunds_all_attempts(self):
        self.d.tick()
        self.api.ready = []
        for row, state in zip(self.api.rows, ("pending", "queued")):
            error = HTTPError("node", 404, "never started", {}, None)
            self.addCleanup(error.close)
            row.update(state=state, machine="assigned", output=error)
        self.d.tick()
        self.assertEqual(self.leases(), 0)
        self.assertEqual(list(self.outcomes().values()), [(None, 0)]*3)
        self.d.cleanup()

    def test_cancel_running_batch_recovers_prefix_and_refunds_others(self):
        group = self.batch()
        self.api.rows[0].update(state="running", machine="assigned")
        del self.api.rows[0]["output"]["rows"][1:]
        self.db.execute("UPDATE mi300x.task SET lease=now() WHERE run_key=%s AND token=%s",
                        (self.key, group[2].token))
        replacement = pool_db.claim(self.key, 86400, lab=True)
        self.assertEqual(replacement.series, group[2].series)
        self.assertFalse(self.d.tick())
        states = self.outcomes()
        self.assertEqual([states[t.series] for t in group],
                         [("complete", 1), (None, 0), (None, 2)])
        self.assertEqual(self.leases(), 1)
        self.d.cleanup()

    def test_cancel_still_running_waits_for_next_poll(self):
        self.d.tick()
        self.api.ready = []
        original = self.api.request
        def transitioning(path, *args, **kwargs):
            if path.endswith("/cancel"):
                return dict(id=1, state="running", machine="assigned")
            return original(path, *args, **kwargs)
        with patch.object(self.api, "request", side_effect=transitioning):
            self.assertTrue(self.d.tick())
            self.assertEqual(self.leases(), 2)
        self.d.tick()
        self.assertEqual(self.leases(), 0)
        self.d.cleanup()

    def test_disabled_policy_preserves_queues_and_collects_results(self):
        self.api.agent = dict(enabled=False, failing=None)
        self.assertTrue(self.d.tick())
        self.assertIsNone(self.d.path)
        self.assertEqual(self.leases(), 0)
        self.api.agent["enabled"] = True
        self.assertTrue(self.d.tick())
        self.assertEqual(self.leases(), 2)
        self.api.rows[0]["state"] = "running"
        self.api.rows[1]["state"] = "queued"
        self.api.agent["enabled"] = False
        self.api.job.update(sessionId=888, awaitingReply=True, intent="private job text")
        self.api.ready = []
        with patch("builtins.print") as output:
            self.assertTrue(self.d.tick())
        self.assertIn("sessionId=888", str(output.call_args_list))
        self.assertIn("awaitingReply=True", str(output.call_args_list))
        self.assertNotIn("private job text", str(output.call_args_list))
        self.assertEqual(self.leases(), 2)
        self.succeed(0)
        self.api.ready = [machine()]
        self.assertTrue(self.d.tick())
        self.assertEqual(self.leases(), 1)
        self.assertEqual(len(self.api.rows), 2)
        self.api.agent["enabled"] = True
        self.api.job["awaitingReply"] = False
        self.assertTrue(self.d.tick())
        self.assertEqual(self.leases(), 2)
        self.d.cleanup()

    def test_restarted_job_refills_global_queue_despite_14_assigned_tasks(self):
        self.args.run_key = self.key = "mgpusim-mi300x-" + uuid.uuid4().hex
        self.args.max_in_flight = 128
        self.args.queue_depth = 6
        self.args.sample_memory = [("smollm2_inference", 16384)]
        self.api = FakeAPI(self.key)
        # Each machine has room for two small tasks, but none of the big tasks.
        self.api.ready = [machine(usedCores=6, scheduledMemoryMb=8192) for _ in range(4)]
        self.series = [dict(example(i+1), sample="smollm2_inference" if i < 14 else "instruction_cost")
                       for i in range(100)]
        report_db.transaction(lambda db: pool_db.seed(
            db, self.key, dict(enumerate(self.series)), "test", "sha", 1))
        self.db.execute("UPDATE mi300x.task SET lab_only=true WHERE run_key=%s AND series<14", (self.key,))
        # Restore the journal of a legacy job with eight slots plus six spares.
        self.api.agent = None
        self.d = self.dispatcher()
        self.d.tick()
        self.assertEqual(len(self.api.rows), 14)
        self.assertTrue(all(group[0].series < 14 for group in self.d.active.values()))
        self.api.agent = dict(enabled=True, failing=None)
        self.d = self.dispatcher()
        self.d.restore()
        self.d.tick()
        self.assertEqual(len(self.api.rows), 14+6)
        self.assertTrue(all(self.d.active[i][0].series >= 14 for i in range(14, 20)))

        # Queue depth is a global task count. Already queued work counts
        # towards 64, but neither machine pending nor free slots change it.
        self.args.queue_depth = 64
        for row in self.api.rows[14:]:
            row["state"] = "queued"
        self.d.tick()
        self.assertEqual(len(self.api.rows), 14+64)
        for row in self.api.rows[20:]:
            row["state"] = "queued"
        self.d.tick()
        self.assertEqual(self.leases(), 14+64)
        self.succeed(14)
        self.d.tick()
        self.assertEqual(len(self.api.rows), 14+64+1)
        self.assertEqual(self.leases(), 14+64)
        self.d.cleanup()

    def test_eager_assignment_still_respects_configuration_cap(self):
        self.args.queue_depth = 1
        self.api.ready = [machine(usedCores=8)]
        # The fake head immediately moves each appended task to pending.
        self.d.tick()
        self.assertEqual(self.leases(), 1)
        self.d.tick()
        self.assertEqual(self.leases(), 2)
        self.d.tick()
        self.assertEqual(len(self.api.rows), 2)
        self.d.cleanup()

    def test_legacy_head_without_policy_endpoint(self):
        self.api.agent = None
        self.args.queue_depth = 1
        self.args.max_in_flight = 3
        self.api.ready = [machine(usedCores=7)]
        self.assertTrue(self.d.tick())
        self.assertEqual(self.leases(), 2)
        self.assertTrue(self.d.tick())
        self.assertEqual(len(self.api.rows), 2)
        self.api.rows[0]["state"] = "running"
        self.d.tick()
        self.assertEqual(self.leases(), 3)
        self.d.cleanup()

    def test_packed_claim_replays_after_ambiguous_commit(self):
        tokens = [uuid.uuid4() for _ in range(3)]
        self.args.batch_size = 2
        self.db.execute("UPDATE mi300x.task SET estimate=20 WHERE run_key=%s", (self.key,))
        def claim():
            return pool_db.claim_batch(
                self.key, 1800, 3, lab=False,
                pack=lambda tasks: slaim_batch.pack(self.args, self.series, tasks, 1))
        with patch("pool_db.uuid.uuid4", side_effect=tokens*2):
            first = claim()
            replay = claim()
        self.assertEqual([[t.token for t in g] for g in first], [tokens[:2]])
        self.assertEqual([[t.token for t in g] for g in replay], [tokens[:2]])
        self.assertTrue(all(t.seconds_left > 1800 for g in first for t in g))
        self.assertEqual(self.leases(), 2)
        self.assertEqual(sorted(attempts for _, attempts in self.outcomes().values()), [0, 1, 1])
        self.d.refund(first[0])

    def test_capacity_loss_refunds_waiting_but_preserves_running(self):
        self.d.tick()
        self.api.rows[0]["state"] = "running"
        self.api.ready = []
        self.d.tick()
        self.assertEqual(self.leases(), 1)
        self.assertEqual(list(self.d.active), [0])
        self.assertEqual(self.api.rows[1]["state"], "cancelled")
        self.api.ready = [machine()]
        self.d.tick()
        self.assertEqual(self.leases(), 2)
        self.d.cleanup()

    def test_stale_result_does_not_advance_series(self):
        self.d.tick()
        task = self.d.active[0][0]
        self.succeed(0)
        self.api.rows[0]["output"]["rows"][0]["run"] = "other"
        self.api.ready = []
        self.d.tick()
        self.assertEqual(self.db.execute(
            "SELECT outcome,lease,attempts FROM mi300x.task WHERE run_key=%s AND series=%s "
            "AND position=0", (self.key, task.series)).fetchone(), (None, None, 1))
        self.d.cleanup()

    def test_closed_pool_and_lab_only(self):
        task = pool_db.claim(self.key, 86400)
        report_db.transaction(lambda db: pool_db.defer(db, self.key, task, lab_only=True))
        self.d.tick()
        self.assertIn(task.series, [t.series for group in self.d.active.values() for t in group])
        self.db.execute("UPDATE mi300x.pool SET closed=true WHERE run_key=%s", (self.key,))
        self.assertFalse(self.d.tick())
        self.d.cleanup()
        self.assertEqual(self.api.end, "jobs/1/cancel")
        self.assertEqual(self.leases(), 0)
        self.assertFalse(pool_db.claim_batch(self.key, 86400, 2, lab=True))

    def test_recover_closed_pool_only_with_journal_and_same_revision(self):
        self.d.tick()
        self.db.execute("UPDATE mi300x.pool SET closed=true WHERE run_key=%s", (self.key,))
        self.args.poll_seconds = 30
        with patch("pathlib.Path.cwd", return_value=Path(__file__).resolve().parents[3]), \
                patch("subprocess.check_output", side_effect=["sha", b"", "other", b"", "sha", b""]), \
                patch("workflow.pool_reference", return_value=dict(series=self.series)), \
                patch("slaim_api.Client", return_value=self.api), patch("signal.signal") as install:
            with self.assertRaises(ValueError):
                lab_worker.validate_checkout(self.args)
            with self.assertRaises(ValueError):
                feeder.main(self.args)
            self.assertEqual(self.leases(), 2)
            feeder.main(self.args)
            self.assertIn(signal.SIGHUP, [call.args[0] for call in install.call_args_list])
        self.assertEqual(self.api.end, "jobs/1/cancel")
        self.assertEqual(self.leases(), 0)

    def test_temporary_database_outage_keeps_remote_results(self):
        self.d.tick()
        self.api.accepting = False
        self.succeed(0)
        self.succeed(1)
        self.args.poll_seconds = 0
        transaction = feeder.transaction
        errors = [psycopg.OperationalError(), TimeoutError()]

        def intermittent(operation):
            if errors:
                self.assertEqual(self.leases(), 2)
                self.assertIsNone(self.api.end)
                raise errors.pop()
            return transaction(operation)

        with patch("slaim_worker.transaction", side_effect=intermittent):
            self.d.run("sha")
        self.assertEqual(self.api.end, "jobs/1/close")
        self.assertEqual(self.db.execute(
            "SELECT count(*), sum(attempts) FROM mi300x.task WHERE run_key=%s "
            "AND outcome='complete'", (self.key,)).fetchone(), (2, 2))

    def test_close_drains_and_collects_other_results_while_worker_unreachable(self):
        self.d.tick()
        self.api.accepting = False
        self.succeed(0)
        self.succeed(1)
        output = self.api.rows[0]["output"]
        self.api.rows[0]["output"] = HTTPError("node", 502, "offline", {}, None)
        self.addCleanup(self.api.rows[0]["output"].close)
        self.assertTrue(self.d.tick())
        self.assertEqual(list(self.d.active), [0])
        self.assertEqual(self.leases(), 1)
        self.api.rows[0]["output"] = output
        self.assertFalse(self.d.tick())
        self.d.cleanup()
        self.assertEqual(self.api.end, "jobs/1/close")
        self.assertEqual(len(self.api.rows), 2)
        self.assertEqual(self.leases(), 0)
        self.assertEqual(self.db.execute("SELECT count(*) FROM mi300x.task WHERE run_key=%s "
                                         "AND outcome='complete'", (self.key,)).fetchone()[0], 2)

    def test_unreachable_output_has_a_deadline(self):
        self.d.tick()
        self.api.accepting = False
        self.succeed(0)
        self.api.rows[0]["output"] = URLError("offline")
        self.d.unavailable[0] = time.monotonic() - 901
        self.d.tick()
        self.assertEqual(list(self.d.active), [1])
        self.assertEqual(self.leases(), 1)
        self.d.cleanup()

    def test_close_before_append_refunds_only_refused_batch(self):
        self.d.tick()
        self.api.rows[0]["state"] = "running"
        self.succeed(1)
        original = self.d.submit
        def close_then_submit():
            self.api.accepting = False
            original()
        with patch.object(self.d, "submit", side_effect=close_then_submit):
            self.assertTrue(self.d.tick())
        self.assertEqual(list(self.d.active), [0])
        self.assertEqual(self.leases(), 1)
        self.assertEqual(self.db.execute("SELECT sum(attempts) FROM mi300x.task WHERE run_key=%s",
                                         (self.key,)).fetchone()[0], 2)
        self.d.cleanup()
