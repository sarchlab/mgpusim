"""Check the Actions contract and exercise legacy SQL pools on a disposable database."""
from contextlib import redirect_stdout
import gzip
from hashlib import sha256
import io
import json
import os
import shutil
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch
import uuid

import psycopg

import pool
import pool_plan
import pool_worker
import report_db
import workflow
from test_pool import example

HERE = Path(__file__).resolve().parent
WORKFLOWS = HERE.parents[2]/".github/workflows"
ADMIN = os.getenv("CALIBRATION_REPORT_TEST_ADMIN_DSN")
INGEST = os.getenv("CALIBRATION_REPORT_TEST_DSN")


def cli(*args):
    with patch("sys.argv", ["pool.py", *args]), redirect_stdout(io.StringIO()) as log:
        pool.main()
    return dict(line.split("=", 1) for line in log.getvalue().splitlines() if "=" in line)


def script(path, content):
    path.write_text(content)
    path.chmod(0o755)


class WorkflowTest(unittest.TestCase):
    def test_calibration_mode_by_device(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            script(root/"probe", '#!/bin/sh\nprintf "%s\\n" "$@" > arguments\n')
            for device in ("mi300x", "mi355x"):
                with self.subTest(device=device):
                    out = root/device
                    workflow.run_case(root/"probe", {"args": ["-num-blocks=8"]}, out, 10, device=device)
                    flags = (out/"arguments").read_text().splitlines()
                    self.assertIn(f"-gpu={device}", flags)
                    self.assertEqual(flags.count("-calibration-mode"), 1)
                    self.assertNotIn("-mi300x-xcd-skew", flags)
                    self.assertNotIn("-instruction-translation-probe", flags)
                    self.assertEqual(flags[-1], "-num-blocks=8")

    def test_simulator_collects_garbage_early(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            script(root/"probe", '#!/bin/sh\necho "$GOGC $OTHER" > environment\n')
            for i, (env, want) in enumerate((
                    (None, "50"), ({"OTHER": "kept"}, "50 kept"), ({"GOGC": "100"}, "100"))):
                with self.subTest(env=env), patch.dict("os.environ"):
                    os.environ.pop("GOGC", None)
                    workflow.run_case(root/"probe", {"args": []}, root/str(i), 10, env=env)
                    self.assertEqual((root/str(i)/"environment").read_text().strip(), want)

    def test_mi355x_manifest(self):
        key = workflow.run_key("v5.8.0", "123", "mi355x")
        self.assertEqual(key, "mgpusim-mi355x-v5.8.0")
        ref = workflow.pool_reference(key)
        rows = pool_plan.select(ref, None)
        self.assertEqual(len(list(pool_plan.tasks(rows))), 3056)
        self.assertEqual(workflow.point_count(rows.values()), 455486)
        definitions = workflow.benchmark_definitions(rows.values())
        self.assertEqual(len(definitions), 44)
        promoted = {b: d["promote"] for b, d in definitions.items() if "promote" in d}
        self.assertEqual(promoted, {"code_fetch_latency": "loops"})
        for definition in definitions.values():
            self.assertEqual(set(definition["values"]), {"mi355x", "mgpusim"})
            self.assertNotIn("divide_by_x", definition)
            self.assertNotIn("display_level", definition)
            self.assertNotIn("promote_breaks", definition)
        row = rows[0]
        case = row["cases"][0]
        points = workflow.case_points(row, case, {"status": "failed", "reason": "test"})
        self.assertEqual(points[0]["values"]["mi355x"], case["launches"][0][-1])
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            script(root/"probe", '#!/bin/sh\nprintf "%s\\n" "$@" > arguments\n')
            workflow.run_case(root/"probe", case, root/"out", 10, device=row["device"])
            flags = (root/"out/arguments").read_text().splitlines()
            self.assertEqual(flags[:2], ["-arch=cdna4", "-gpu=mi355x"])
            self.assertIn("-timing", flags)
            self.assertIn("-verify", flags)
            self.assertNotIn("-gpu=mi300x", flags)

    @unittest.skipUnless(ADMIN and INGEST, "needs disposable PostgreSQL")
    def test_preview_stores_chart_defaults(self):
        env = dict(CALIBRATION_REPORT_DSN=INGEST, GITHUB_SHA="test", VERSION="test", TAG="",
                   BENCHMARK="", GITHUB_RUN_ID=uuid.uuid4().hex)
        expected = [
            ("instruction_cost", "ops_per_iter", None, "program", None),
            ("instruction_pointer_chase", None, True, "program", None),
            ("sequential_memory_scan", None, True, None, None),
            ("strided_write", "lane_stride_bytes", None, None, [256, 32768]),
        ]
        # Plan just one real series of each benchmark in the disposable database.
        rows = workflow.read_reference(workflow.REFERENCES)["series"]
        sample = [next(r for r in rows if r["benchmark"] == b) for b, *_ in expected]
        with patch.dict(os.environ, env), patch.object(workflow, "pool_reference", return_value={"series": sample}):
            key = cli("plan", "--device", "mi300x")["run_key"]
        with psycopg.connect(ADMIN) as db:
            self.assertEqual(db.execute(
                "SELECT b.key, b.promote, b.divide_by_x, b.display_level, b.promote_breaks "
                "FROM cr.benchmarks b JOIN cr.runs r ON r.id = b.run_id "
                "WHERE r.key = %s ORDER BY b.key", (key,)).fetchall(), expected)

    @unittest.skipUnless(ADMIN and INGEST, "needs disposable PostgreSQL")
    def test_two_devices_share_logical_run(self):
        tag = "vtest-" + uuid.uuid4().hex
        env = dict(CALIBRATION_REPORT_DSN=INGEST, GITHUB_SHA="test", VERSION=tag, TAG=tag,
                   BENCHMARK="empty_kernel", GITHUB_RUN_ID="123")
        with patch.dict(os.environ, env), psycopg.connect(ADMIN) as db:
            plan = cli("plan", "--device", "both")
            keys = json.loads(plan["run_keys"])
            self.assertEqual(plan["failed"], "false")
            self.assertEqual(len(json.loads(plan["slots"])), 40)
            for device, key in zip(("mi300x", "mi355x"), keys, strict=True):
                self.assertEqual(key, f"mgpusim-{device}-{tag}")
                self.assertEqual(db.execute(
                    "SELECT logical_run, device_key FROM cr.runs WHERE key=%s",
                    (key,)).fetchone(), (tag, device.upper()))
                self.assertGreater(db.execute(
                    "SELECT count(*) FROM mi300x.task WHERE run_key=%s", (key,)).fetchone()[0], 0)

    @patch("sys.stderr", io.StringIO())
    def test_partial_plan_failure_runs_and_finalizes_other_device(self):
        env = dict(GITHUB_SHA="test", VERSION="test", TAG="", BENCHMARK="", GITHUB_RUN_ID="1")
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, env, GITHUB_STEP_SUMMARY=tmp+"/summary"), \
                patch.object(workflow, "pool_reference", side_effect=[ValueError("bad manifest"), {"series": [example()]}]), \
                patch.object(report_db, "transaction", side_effect=[1, ({"state": "completed"}, 0)]) as tx:
            plan = cli("plan", "--device", "both")
            self.assertEqual(plan["failed"], "true")
            self.assertEqual(json.loads(plan["run_keys"]), ["mgpusim-mi355x-preview-1"])
            self.assertEqual(plan["slots"], "[1]")
            os.environ.update(RUN_KEYS=plan["run_keys"], PLAN_FAILED=plan["failed"])
            with self.assertRaisesRegex(SystemExit, "failed to open"):
                cli("finalize")
            self.assertEqual(tx.call_count, 2)

    @patch("sys.stderr", io.StringIO())
    def test_one_gate_or_summary_error_does_not_suppress_the_other(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, RUN_KEYS='["a", "b"]',
                GITHUB_STEP_SUMMARY=tmp+"/summary"), patch.object(report_db, "transaction",
                side_effect=[TimeoutError(), ({"queued": 2}, 2), ValueError(), ({"state": "completed"}, 0)]):
            self.assertEqual(cli("gate")["slots"], "[1, 2]")
            with self.assertRaisesRegex(SystemExit, "for a"):
                cli("finalize")
            self.assertIn("completed", Path(tmp, "summary").read_text())

    @unittest.skipUnless(ADMIN and INGEST, "needs disposable PostgreSQL")
    @patch("sys.stderr", io.StringIO())
    def test_dual_replan_skips_only_an_exact_completed_peer(self):
        env = dict(CALIBRATION_REPORT_DSN=INGEST, GITHUB_SHA="test", VERSION="test", TAG="",
                   BENCHMARK="", GITHUB_RUN_ID=uuid.uuid4().hex)
        row = example(sizes=(1,))
        refs = {"mi300x": {"series": [row]}, "mi355x": {"series": [dict(row, device="mi355x")]}}
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, env, RUNNER_TEMP=tmp,
                GITHUB_STEP_SUMMARY=tmp+"/summary"), psycopg.connect(ADMIN, autocommit=True) as db, \
                patch.object(workflow, "pool_reference", side_effect=lambda key: refs[key.split("-")[1]]), \
                patch.object(pool_worker, "prepare", return_value=("binary", {})), \
                patch.object(workflow, "run_case", return_value=dict(status="complete",
                    launches=[["kernel", 1, 1, 1, 1, 1, 1, 88]])):
            missing = refs.pop("mi355x")
            partial = cli("plan", "--device", "both")
            first, = json.loads(partial["run_keys"])
            os.environ.update(RUN_KEYS=partial["run_keys"], PLAN_FAILED=partial["failed"])
            cli("worker", "--started", str(int(time.time())), "--slot", "1")
            with self.assertRaisesRegex(SystemExit, "failed to open"):
                cli("finalize")
            snapshot = """
                SELECT r.state, r.revision, p.closed, p.deadline, t.token, t.attempts, t.outcome
                FROM cr.runs r JOIN mi300x.pool p ON p.run_key=r.key
                JOIN mi300x.task t ON p.run_key=t.run_key WHERE r.key=%s
            """
            before = db.execute(snapshot, (first,)).fetchone()
            self.assertEqual((before[0], before[2], before[-1]), ("completed", True, "complete"))
            with self.assertRaises(psycopg.errors.ObjectNotInPrerequisiteState):
                cli("plan", "--device", "mi300x")
            refs["mi355x"] = missing
            plan = cli("plan", "--device", "both")
            self.assertEqual(plan["failed"], "false")
            self.assertEqual(plan["slots"], "[1]")
            self.assertEqual(json.loads(plan["run_keys"]), [first, first.replace("mi300x", "mi355x")])
            with self.assertRaisesRegex(SystemExit, "No calibration"):
                cli("plan", "--device", "both", "--rounds", "1")
            self.assertEqual(db.execute(snapshot, (first,)).fetchone(), before)
            db.execute("UPDATE mi300x.task SET outcome=NULL WHERE run_key=%s", (first,))
            self.assertEqual(cli("plan", "--device", "both")["failed"], "true")

    @unittest.skipUnless(ADMIN and INGEST, "needs disposable PostgreSQL")
    def test_shared_worker_orders_claims_and_finalizes_despite_peer_exhaustion(self):
        env = dict(CALIBRATION_REPORT_DSN=INGEST, GITHUB_SHA="test", VERSION="test", TAG="",
                   BENCHMARK="", GITHUB_RUN_ID=uuid.uuid4().hex)

        def reference(key):
            row = example()
            if key.startswith("mgpusim-mi355x-"):
                row["device"] = "mi355x"
            return {"series": [row]}

        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, env, RUNNER_TEMP=tmp,
                GITHUB_STEP_SUMMARY=tmp+"/summary"), psycopg.connect(ADMIN, autocommit=True) as db, \
                patch.object(workflow, "pool_reference", side_effect=reference), \
                patch.object(pool_worker, "prepare", return_value=("binary", {})), \
                patch.object(workflow, "run_case", return_value=dict(status="complete",
                    launches=[["kernel", 1, 1, 1, 1, 1, 1, 88]])) as run:
            plan = cli("plan", "--device", "both")
            self.assertEqual(plan["slots"], "[1, 2]")
            os.environ["RUN_KEYS"] = plan["run_keys"]
            first, second = json.loads(plan["run_keys"])
            db.execute("UPDATE mi300x.task SET attempts=3 WHERE run_key=%s AND position=1", (first,))
            with patch("pool_db.random.choices", side_effect=[[first], [second], [second]]):
                cli("worker", "--started", str(int(time.time())), "--slot", "1")
            self.assertEqual([(call.kwargs["device"], call.args[1]["x"]) for call in run.call_args_list],
                             [("mi300x", 1), ("mi355x", 1), ("mi355x", 2)])
            self.assertEqual(cli("gate", "--round", "1")["slots"], "[]")
            with self.assertRaisesRegex(SystemExit, first):
                cli("finalize")
            with patch("sys.stderr", io.StringIO()):
                retry = cli("plan", "--device", "both")
            self.assertEqual(retry["failed"], "true")
            self.assertEqual(json.loads(retry["run_keys"]), [second])
            self.assertEqual(retry["slots"], "[]")
            states = dict(db.execute("SELECT key,state FROM cr.runs WHERE key IN (%s,%s)", (first, second)))
            self.assertEqual(states, {first: "failed", second: "completed"})

    def test_release_and_preview_only_publish_task_pools(self):
        try:
            import yaml
        except ImportError:
            self.skipTest("needs PyYAML")

        content = (WORKFLOWS/"mi300x_release_calibration.yml").read_text()
        # Keep literal GitHub keys such as "on" instead of YAML 1.1 booleans.
        release = yaml.load(content, Loader=yaml.BaseLoader)
        self.assertEqual(set(release["on"]), {"release", "workflow_dispatch"})
        self.assertEqual(release["on"]["release"]["types"], ["published"])
        inputs = release["on"]["workflow_dispatch"]["inputs"]
        self.assertEqual(set(inputs), {"device", "benchmark"})
        self.assertEqual(inputs["device"]["options"], ["mi300x", "mi355x", "both"])
        self.assertEqual(inputs["device"]["default"], "mi300x")
        self.assertEqual(release["permissions"], {"contents": "read"})
        self.assertEqual(release["concurrency"], {
            "group": "mi300x-calibration-${{ github.event_name }}-${{ github.event.release.tag_name || github.run_id }}",
            "queue": "max",
        })
        self.assertEqual(set(release["jobs"]), {"plan"})
        plan = release["jobs"]["plan"]
        self.assertIn("!github.event.release.prerelease", plan["if"])
        self.assertIn("github.event_name == 'workflow_dispatch'", plan["if"])
        self.assertNotIn("strategy", plan)
        self.assertEqual(plan["timeout-minutes"], "360")
        checkout, go, python, build, upload, publish = plan["steps"]
        self.assertEqual(checkout["with"]["persist-credentials"], "false")
        self.assertEqual(go["uses"], "actions/setup-go@v7")
        self.assertEqual(go["with"]["go-version-file"], "go.mod")
        self.assertEqual(python["with"]["python-version"], "3.12")
        self.assertEqual(plan["env"]["RELEASE"], "gpu_perf_scripts/calibration/release")
        self.assertIn("github.event_name == 'release' && 'both' || inputs.device", plan["env"]["DEVICE"])
        self.assertIn("inputs.benchmark", plan["env"]["BENCHMARK"])
        for step, action in ((build, "build"), (upload, "upload")):
            self.assertEqual(step["run"], f'python "$RELEASE/task_artifacts.py" {action} '
                             '--device "$DEVICE" --output "$RUNNER_TEMP/samples"')
        self.assertNotIn("env", build)
        self.assertNotIn("slaim", content.lower())
        for step in (upload, publish):
            self.assertEqual(step["env"]["CALIBRATION_REPORT_URL"], "${{ vars.CALIBRATION_REPORT_URL }}")
            self.assertEqual(step["env"]["CALIBRATION_REPORT_PROJECT_TOKEN"],
                             "${{ secrets.CALIBRATION_REPORT_PROJECT_TOKEN }}")
        self.assertEqual(publish["run"], 'python "$RELEASE/task_producer.py" plan --device "$DEVICE" '
                         '--manifest "$RUNNER_TEMP/samples/published.json"')
        env = publish["env"]
        self.assertEqual(env["TAG"], "${{ github.event.release.tag_name }}")
        self.assertIn("github.ref_name", env["VERSION"])
        self.assertEqual(content.count("secrets."), 2)
        for retired in ("mi300x_device_calibration.yml", "mi300x_calibration_batch.yml"):
            self.assertFalse((WORKFLOWS/retired).exists())

    @unittest.skipUnless(ADMIN and INGEST, "needs disposable PostgreSQL")
    def test_fixture_failure_then_recovery(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            # Only the build and network commands are replaced. Run the shell
            # helper, digest check, simulator subprocess and SQLite reader.
            script(root/"go", """#!/bin/bash
set -eu
cp "$GITHUB_WORKSPACE/sample" "$3"
""")
            script(root/"curl", """#!/bin/bash
set -eu
test -f "$GITHUB_WORKSPACE/available" || exit 22
printf fixture > "$5"
""")
            script(root/"sample", """#!/usr/bin/env python3
import os, sqlite3, sys
assert "CALIBRATION_REPORT_DSN" not in os.environ
if "aiter_rope" in sys.argv[0]:
    assert open(os.environ["AITER_ROPE_HSACO"]).read() == "fixture"
with sqlite3.connect("timing.sqlite3") as db:
    db.execute("CREATE TABLE mgpusim_kernel_dispatches (TaskID, Location, Kernel, GridX, GridY, GridZ, GroupX, GroupY, GroupZ, StartPS, EndPS)")
    db.execute("INSERT INTO mgpusim_kernel_dispatches VALUES(1,'gpu','kernel',1,1,1,1,1,1,0,88000)")
""")
            catalog = root/"amd/benchmarks/aiter/rope/kernels.json"
            catalog.parent.mkdir(parents=True)
            catalog.write_text(json.dumps({"sha256": sha256(b"fixture").hexdigest()}))
            case = dict(x=1, case=1, args=[], launches=[["kernel", 1, 1, 1, 1, 1, 1, 100]])
            series = [dict(benchmark=b, sample=b, parameters={}, axis="size", kind="full",
                           cases=[case]) for b in ("aiter_rope", "other")]
            reference = root/"reference.gz"
            with gzip.open(reference, "wt") as out:
                json.dump({"series": series}, out)
            env = dict(CALIBRATION_REPORT_DSN=INGEST, GITHUB_SHA="test", VERSION="test", TAG="",
                       BENCHMARK="", GITHUB_RUN_ID=uuid.uuid4().hex, GITHUB_WORKSPACE=tmp,
                       RUNNER_TEMP=tmp, GITHUB_STEP_SUMMARY=str(root/"summary"),
                       PATH=tmp+os.pathsep+os.environ["PATH"])
            with patch.dict(os.environ, env), patch.object(workflow, "REFERENCES", [reference]):
                plan = cli("plan", "--rounds", "2")
                self.assertEqual(json.loads(plan["slots"]), [1, 2])
                os.environ["RUN_KEY"] = key = plan["run_key"]
                worker = ("worker", "--started", str(int(time.time())), "--slot", "1")
                cli(*worker)
                self.assertEqual(cli("gate", "--rounds", "2", "--round", "1")["slots"], "[1]")
                with psycopg.connect(ADMIN) as db:
                    rows = db.execute("SELECT sample,outcome FROM mi300x.task WHERE run_key=%s ORDER BY sample",
                                      (key,)).fetchall()
                self.assertEqual(rows, [("aiter_rope", None), ("other", "complete")])
                (root/"available").touch()
                cli(*worker)
                self.assertEqual(cli("gate", "--rounds", "2", "--round", "2")["slots"], "[]")
                cli("finalize")
                with psycopg.connect(ADMIN) as db:
                    self.assertEqual(db.execute("SELECT state FROM cr.runs WHERE key=%s",
                                                (key,)).fetchone(), ("completed",))

    def test_fixture_checks_downloads_with_shasum_without_jq(self):
        with tempfile.TemporaryDirectory(prefix="worker with spaces ") as tmp:
            root = Path(tmp)
            catalog = root/"amd/benchmarks/aiter/rope/kernels.json"
            catalog.parent.mkdir(parents=True)
            digest = sha256(b"fixture").hexdigest()
            catalog.write_text(json.dumps({"sha256": digest}))
            (root/"python3").symlink_to(sys.executable)
            for name in ("tr", "shasum"):
                (root/name).symlink_to(shutil.which(name))
            script(root/"curl", '#!/bin/sh\nprintf "%s" "$6" > url\nprintf "%s" "$CONTENT" > "$5"\n')
            command = ["/bin/bash", HERE/"pool_fixture.sh", "aiter_rope", "0", "0"]
            env = dict(GITHUB_WORKSPACE=tmp, PATH=tmp)
            with self.assertRaises(subprocess.CalledProcessError):
                subprocess.run(command, env=dict(env, CONTENT="corrupt"), cwd=root,
                               check=True, capture_output=True)
            self.assertFalse((root/"env").exists())
            subprocess.run(command, env=dict(env, CONTENT="fixture"), cwd=root, check=True)
            self.assertIn("AITER_ROPE_HSACO=", (root/"env").read_text())
            expected = "https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1/"
            self.assertEqual((root/"url").read_text(), expected+f"aiter-rope-gfx942-{digest[:12]}.hsaco")
            upstream = "https://example.org/fixture.hsaco"
            catalog.write_text(json.dumps({"sha256": digest, "upstream": upstream}))
            subprocess.run(command, env=dict(env, CONTENT="fixture"), cwd=root, check=True)
            self.assertEqual((root/"url").read_text(), upstream)

    def test_tier5_source_archive_and_cache(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            revision = "0123456789abcdef"*2+"01234567"
            source = root/f"gpu_benchmarks-{revision}"
            helper = source/"tier5/llama_common"
            helper.mkdir(parents=True)
            (helper/"requirements.txt").touch()
            # The real helper reads its cases from the sibling benchmark folders.
            (source/"tier5/tinystories_inference").mkdir()
            (source/"tier5/tinystories_inference/params.json").touch()
            (helper/"weights.py").write_text("""
import pathlib, sys
assert sys.argv[1] == "--bundle" and sys.argv[3] == "--ids"
assert (pathlib.Path(__file__).parents[1]/"tinystories_inference/params.json").exists()
inputs = pathlib.Path(sys.argv[2])/"inputs"
inputs.mkdir()
(inputs/(sys.argv[4]+".bin")).touch()
""")
            # Serve the archive locally. Any use of git fails, as on a worker
            # without it or with one too old for partial clones.
            shutil.make_archive(root/"archive", "gztar", root, source.name)
            shutil.rmtree(source)
            script(root/"curl", '#!/bin/sh\nprintf "%s" "$6" > url\ncp archive.tar.gz "$5"\n')
            script(root/"git", "#!/bin/sh\nexit 128\n")
            scripts = root/"gpu_perf_scripts/calibration/release"
            scripts.mkdir(parents=True)
            (scripts/"prepare_tier5.py").write_text(f"""
from pathlib import Path
Path("gfx942").mkdir()
Path("tier5-10.2-gfx942.tar.gz").touch()
Path("env").write_text("TIER5_BUNDLE=" + str(Path("gfx942").resolve()))
Path("version").write_text("revision={revision}")
""")
            (root/"python3").symlink_to(sys.executable)
            env = dict(os.environ, GITHUB_WORKSPACE=tmp, PIP_NO_INDEX="1",
                       PATH=tmp+os.pathsep+os.environ["PATH"])
            env.pop("CALIBRATION_REPORT_DSN", None)
            for idx in ("0", "1"):
                subprocess.run(["bash", HERE/"pool_fixture.sh", "tier5", "7", idx],
                               env=env, cwd=root, check=True)
                self.assertTrue((root/"gfx942"/"inputs"/(idx+".bin")).exists())
            self.assertEqual((root/"url").read_text(),
                             f"https://github.com/sarchlab/gpu_benchmarks/archive/{revision}.tar.gz")

    def test_tier5_replaces_shared_inputs_only_after_success(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root/"env").touch()
            (root/"weights/bin").mkdir(parents=True)
            (root/"weights/bin/python").symlink_to(sys.executable)
            inputs = root/"gfx942/inputs"
            inputs.mkdir(parents=True)
            weights = inputs/"100.fp16.bin"
            prompt = inputs/"prompt.512.1.1.bin"
            for path in (weights, prompt):
                path.write_bytes(b"old")
            helper = root/"source/tier5/llama_common/weights.py"
            helper.parent.mkdir(parents=True)
            helper.write_text("""
import pathlib, sys
inputs = pathlib.Path(sys.argv[2]) / "inputs"
inputs.mkdir(exist_ok=True)
for name in ("100.fp16.bin", "prompt.512.1.1.bin"):
    (inputs / name).write_bytes(b"partial")
print("partial", flush=True)
if input() == "fail":
    sys.exit(1)
for path in inputs.iterdir():
    path.write_bytes(b"complete")
""")
            command = ["bash", HERE/"pool_fixture.sh", "tier5", "7", "0"]
            env = dict(os.environ, GITHUB_WORKSPACE=tmp)
            for action in ("fail", "finish"):
                with weights.open("rb") as reader, subprocess.Popen(
                        command, cwd=root, env=env, stdin=subprocess.PIPE,
                        stdout=subprocess.PIPE, text=True) as child:
                    self.assertEqual(child.stdout.readline().strip(), "partial")
                    # A running simulator can open either file during generation.
                    observed = [path.read_bytes() for path in (weights, prompt)]
                    child.communicate(action + "\n", timeout=10)
                    self.assertEqual(observed, [b"old", b"old"])
                    self.assertEqual(reader.read(), b"old")
                    self.assertEqual(child.returncode, int(action == "fail"))
                for path in (weights, prompt):
                    self.assertEqual(path.read_bytes(), b"old" if action == "fail" else b"complete")
                self.assertEqual(list(inputs.parent.glob(".weights.*")), [])
