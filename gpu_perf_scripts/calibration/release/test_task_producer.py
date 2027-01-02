"""Offline checks for task-source submission and HTTP replay semantics."""
from contextlib import redirect_stderr, redirect_stdout
import hashlib
import io
import json
from pathlib import Path
import tempfile
import os
import unittest
from unittest.mock import Mock, patch

import task_api
import task_producer as producer


class ClientTest(unittest.TestCase):
    @patch("task_api.time.sleep")
    @patch("task_api.HTTPSConnection")
    def test_retries_idempotent_uploads_but_not_claims(self, connect, sleep):
        conn = connect.return_value
        conn.getresponse.side_effect = [
            TimeoutError(), Mock(status=503),
            Mock(status=200, read=lambda: b'{"queued":2}'),
        ]
        api = task_api.TaskAPI("private-test")
        self.assertEqual(api.post("submit", {"run": "trial"}), {"queued": 2})
        self.assertEqual(conn.request.call_count, 3)
        self.assertEqual(conn.request.call_args_list[0], conn.request.call_args_list[2])
        self.assertEqual(conn.request.call_args.args[1], "/api/tasks/submit")
        self.assertEqual(conn.request.call_args.args[3]["Authorization"], "Bearer private-test")
        with self.assertRaises(ValueError):
            api.post("claim", {"max": 1})
        self.assertEqual(conn.request.call_count, 3)
        self.assertEqual(conn.close.call_count, 3)
        self.assertEqual(sleep.call_count, 2)

    @patch("task_api.HTTPSConnection")
    def test_no_redirects_no_error_body_or_token_in_logs(self, connect):
        for base in ("http://example.org", "https://user@example.org", "https://example.org?key=bad"):
            with self.assertRaises(ValueError):
                task_api.TaskAPI("private-test", base)
        api = task_api.TaskAPI("private-test")
        for status in (307, 401, 409):
            with self.subTest(status=status):
                conn = connect.return_value
                conn.getresponse.return_value = Mock(status=status, read=lambda: b"private-upstream-error")
                with self.assertRaises(task_api.TaskAPIError) as error:
                    api.post("create", {})
                self.assertEqual(error.exception.status, status)
                self.assertNotIn("private", str(error.exception))
        self.assertEqual(connect.call_count, 3)


def row(device):
    return {
        "benchmark": "example", "sample": "example", "kind": "micro", "axis": "blocks",
        "device": device, "parameters": {"width": 3},
        "cases": [
            {"x": 1, "args": ["-blocks=1"], "parameters": {"special": True},
             "launches": [["example", 1, 1, 1, 1, 1, 1, 21]]},
            {"x": 2, "args": ["-blocks=2"],
             "launches": [["example", 1, 1, 1, 1, 1, 1, ns] for ns in (41, 47)]},
        ],
    }


def artifacts(*names):
    return {
        "source.tar.gz": "a"*64,
        "stage.sh": hashlib.sha256(producer.task_executor.stage_file()).hexdigest(),
        **{name: spec["sha256"] for name, spec in producer.task_artifacts.runtimes(names).items()},
        **{f"{name}-{target}.gz": "b"*64 for name in names for target in producer.task_executor.TARGETS},
    }


class ProducerTest(unittest.TestCase):
    def test_request_limits_count_bytes_and_never_split_points(self):
        item = {"task": "1:2", "points": ["μs"] * 20}
        single = {"run": "trial", "tasks": [item]}
        size = len(task_api.encode(single))
        with patch.object(producer, "BODY_LIMIT", size):
            self.assertEqual(list(producer.batches("trial", [item, item])), [single, single])
        with patch.object(producer, "BODY_LIMIT", size - 1):
            with self.assertRaises(ValueError):
                list(producer.batches("trial", [item]))
        groups = list(producer.batches("trial", [item] * 1001))
        self.assertEqual([len(batch["tasks"]) for batch in groups], [1000, 1])

    def run_cli(self, api, *args, build_revision="f"*40, **env):
        settings = dict(GITHUB_SHA="f"*40, VERSION="trial", GITHUB_RUN_ID="12",
                        CALIBRATION_REPORT_PROJECT_TOKEN="ci", **env)
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, settings, clear=True), \
                patch.object(producer, "TaskAPI", return_value=api), \
                redirect_stdout(io.StringIO()) as output, redirect_stderr(io.StringIO()):
            manifest = Path(tmp) / "samples.json"
            files = artifacts("example")
            manifest.write_text(json.dumps({"revision": build_revision, "files": files}))
            with patch("sys.argv", ["task_producer.py", *args, "--manifest", str(manifest)]):
                producer.main()
        return output.getvalue()

    def submit_both(self, **env):
        uploads = []
        def post(action, data):
            uploads.append((action, data))
            return dict(run=data["run"], published=action == "publish", submitted=2, state="running",
                        queued=2, total=2, active=0, succeeded=0, failed=0, cancelled=0)

        def reference(key):
            return {"series": [row(key.split("-")[1])]}

        api = Mock()
        api.post.side_effect = post
        with patch.object(producer.workflow, "pool_reference", side_effect=reference):
            output = self.run_cli(api, "plan", "--device", "both", "--sample-memory", "example=9000", **env)
        return uploads, output

    def test_dual_device_submission_is_replayable_and_keeps_all_launches(self):
        uploads, outputs = self.submit_both()
        self.assertEqual(uploads, self.submit_both()[0])
        for i, device in enumerate(("mi300x", "mi355x")):
            create, submit, publish = uploads[i*3:(i+1)*3]
            self.assertEqual([create[0], submit[0], publish[0]], ["create", "submit", "publish"])
            self.assertIn(producer.workflow.SITE_URL + create[1]["run"], outputs)
            self.assertTrue(all("labOnly" not in task for task in submit[1]["tasks"]))
            self.assertEqual(create[1]["logicalRun"], "preview-12")
            self.assertEqual(create[1]["device"], device.upper())
            self.assertEqual(create[1]["total"], 2)
            self.assertEqual(create[1]["job"]["intent"], producer.LONG_TASKS)
            first, second = submit[1]["tasks"]
            self.assertEqual(len(create[1]["job"]["files"]), 10)
            self.assertEqual(first["work"]["inputs"]["sample.gz"], "example-{os}_{arch}.gz")
            for target in producer.task_executor.TARGETS:
                self.assertEqual(first["work"]["env"]["BIN_SHA_" + target.upper()], "b"*64)
            self.assertEqual(first["work"]["resources"], {"cores": 1, "diskMb": 8192, "memoryMb": 9000})
            self.assertEqual([p["values"] for p in second["points"]],
                             [{device: 41, "mgpusim": None}, {device: 47, "mgpusim": None}])
            self.assertEqual([p["launch"]["index"] for p in second["points"]], [1, 2])
            self.assertEqual(second["points"][0]["non_scaling_params"]["special"], producer.workflow.UNSPECIFIED)
            self.assertNotIn("statuses", first["points"][0])
            self.assertNotIn("estimateMinutes", first["work"])

    def test_only_tasks_over_a_day_carry_an_estimate(self):
        # 2.5 and 10 ms of kernel time, the second in two launches.
        big = dict(row("mi300x"), benchmark="parboil_lbm")
        big["cases"] = [dict(case, launches=[["example", 1, 1, 1, 1, 1, 1, ns] for ns in times])
                        for case, times in zip(big["cases"], ((2_500_000,), (4_000_000, 6_000_000)), strict=True)]
        args = Mock(memory_mb=8192, disk_mb=8192, sample_memory=[])
        for benchmark, expected in (("parboil_lbm", [None, 70*60]), ("altis_bfs", [None, None])):
            selected = {0: dict(big, benchmark=benchmark)}
            plan = producer.declaration("plan", "mi300x", selected, "version", "f"*40, artifacts("example"))
            work = [task["work"] for task in producer.tasks(plan, selected, "f"*40, args)]
            self.assertEqual([w.get("estimateMinutes") for w in work], expected)

    def test_only_automatic_releases_request_spare_capacity(self):
        ref = "refs/tags/v5.8.3"
        release, _ = self.submit_both(GITHUB_EVENT_NAME="release", GITHUB_REF=ref, TAG="v5.8.3")
        preview, _ = self.submit_both(GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_REF=ref, TAG="")
        direct, _ = self.submit_both(TAG="v5.8.3")
        expected = ("This is an automated release calibration. Run at the lowest priority using spare capacity. " +
                    producer.LONG_TASKS)
        jobs = {plan["device"]: plan["job"] for action, plan in release if action == "create"}
        self.assertEqual(set(jobs), {"MI300X", "MI355X"})
        for job in jobs.values():
            self.assertEqual(job["intent"], expected)
            job["intent"] = producer.LONG_TASKS
        self.assertEqual(release, direct)
        self.assertEqual(preview, self.submit_both()[0])

    def test_mixed_plan_selects_only_required_python_runtimes(self):
        samples = ("tinystories_inference", "smollm2_inference", "hipblaslt_gemm")
        selected = {i: dict(row("mi300x"), sample=name, benchmark=name) for i, name in enumerate(samples)}
        files = artifacts(*samples)
        args = Mock(memory_mb=8192, disk_mb=8192, sample_memory=[])
        for indices, count in (((0, 1, 2), 8), ((0, 1), 4), ((2,), 4)):
            subset = {i: selected[i] for i in indices}
            plan = producer.declaration("plan", "mi300x", subset, "version", "f"*40, files)
            actual = plan["job"]["files"]
            self.assertEqual(sum(k.startswith("runtime-") for k in actual), count)
            self.assertEqual(actual, artifacts(*(samples[i] for i in indices)))
            for task in producer.tasks(plan, subset, "f"*40, args):
                work = task["work"]
                sample = work["env"]["MGPU_SAMPLE"]
                tier5 = sample != "hipblaslt_gemm"
                for target in producer.task_executor.TARGETS:
                    os_name, arch = target.split("_", 1)
                    runtime = work["inputs"]["runtime.tar.gz"].format(os=os_name, arch=arch)
                    self.assertEqual(runtime, ("runtime-tier5-" if tier5 else "runtime-") + target + ".tar.gz")
                    spec = producer.task_artifacts.runtime_files(sample)[runtime]
                    self.assertIn("cpython-3.13.18" if tier5 else "cpython-3.14.11", spec["url"])
                    self.assertEqual(work["env"]["TOOL_SHA_" + target.upper()], actual[runtime])

    def test_rejects_manifest_from_another_commit(self):
        ci = Mock()
        with self.assertRaises(SystemExit):
            self.run_cli(ci, "plan", build_revision="a"*40)
        ci.post.assert_not_called()

    def test_incomplete_or_unpublished_build_does_not_create_a_pool(self):
        files = artifacts("example")
        for broken in (None, {"url": "https://example.org/", "sha256": "b"*64}, "bad"):
            binaries = dict(files)
            name = "example-macos_x86_64.gz"
            if broken is None:
                del binaries[name]
            else:
                binaries[name] = broken
            ci = Mock()
            with patch.dict(os.environ, {"GITHUB_SHA": "a"*40, "VERSION": "test"}), \
                    patch.object(producer.workflow, "pool_reference", return_value={"series": [row("mi300x")]}), \
                    self.assertRaises((KeyError, ValueError)):
                producer.publish(ci, "preview", "mi300x", Mock(artifacts=binaries))
            ci.post.assert_not_called()

    def test_release_partial_failure_still_links_the_successful_device(self):
        key = "mgpusim-mi355x-v5.8.2"
        summary = dict(run=key, state="running", published=True, submitted=1,
                       total=1, queued=1, active=0, succeeded=0, failed=0, cancelled=0)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "summary"
            with patch.object(producer, "publish", side_effect=[task_api.TaskAPIError("submit", 409), summary]):
                with self.assertRaisesRegex(SystemExit, "mgpusim-mi300x-v5.8.2"):
                    self.run_cli(Mock(), "plan", "--device", "both", TAG="v5.8.2", GITHUB_STEP_SUMMARY=str(path))
            self.assertIn(producer.workflow.SITE_URL + key, path.read_text())

    def test_configured_origin_controls_api_and_summary(self):
        with patch.dict(os.environ, {"CALIBRATION_REPORT_URL": "https://report.example/"}):
            self.assertEqual(task_api.report_site(), "https://report.example")
        for invalid in ("http://site", "https://user@site", "https://site/path", "https://site?token=x"):
            with patch.dict(os.environ, {"CALIBRATION_REPORT_URL": invalid}), self.assertRaises(ValueError):
                task_api.report_site()
        key = "mgpusim-mi300x-preview-12"
        summary = dict(state="running", total=1, queued=1, active=0, succeeded=0, failed=0, cancelled=0)
        with patch.object(producer, "publish", return_value=summary):
            output = self.run_cli(Mock(), "plan", CALIBRATION_REPORT_URL="https://report.example/")
            self.assertIn("https://report.example/?run=" + key, output)

    def test_mismatched_draft_and_incomplete_publication_fail_closed(self):
        key = "mgpusim-mi300x-preview-12"
        for responses, actions in (
            ([{"run": key, "project": "other"}], ["create"]),
            ([{"run": key}, {}, {"run": key, "published": True, "submitted": 1}], ["create", "submit", "publish"]),
        ):
            ci = Mock()
            ci.post.side_effect = responses
            with patch.object(producer.workflow, "pool_reference", return_value={"series": [row("mi300x")]}):
                with self.assertRaisesRegex(SystemExit, key):
                    self.run_cli(ci, "plan")
            self.assertEqual([call.args[0] for call in ci.post.call_args_list], actions)

    def test_failed_or_cancelled_replay_is_a_failed_submission(self):
        for state in ("failed", "cancelled"):
            summary = dict(state=state, total=1, queued=0, active=0, succeeded=0, failed=0, cancelled=0)
            summary[state] = 1
            with patch.object(producer, "publish", return_value=summary):
                with self.assertRaisesRegex(SystemExit, "mgpusim-mi300x-preview-12"):
                    self.run_cli(Mock(), "plan")
