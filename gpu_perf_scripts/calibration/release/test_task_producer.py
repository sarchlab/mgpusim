"""Offline checks for task-source submission and HTTP replay semantics."""
from contextlib import redirect_stderr, redirect_stdout
import io
import json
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
            Mock(status=200, read=lambda: b'{"queued":2}'), TimeoutError(),
        ]
        api = task_api.TaskAPI("private-test")
        self.assertEqual(api.post("submit", {"run": "trial"}), {"queued": 2})
        self.assertEqual(conn.request.call_count, 3)
        self.assertEqual(conn.request.call_args_list[0], conn.request.call_args_list[2])
        self.assertEqual(conn.request.call_args.args[1], "/api/tasks/submit")
        self.assertEqual(conn.request.call_args.args[3]["Authorization"], "Bearer private-test")
        with self.assertRaises(task_api.TaskAPIError) as error:
            api.post("claim", {"max": 1})
        self.assertIsNone(error.exception.status)
        self.assertEqual(conn.request.call_count, 4)
        self.assertEqual(conn.close.call_count, 4)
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

    def test_token_preflight_fails_closed(self):
        client = Mock()
        for result in ({"project": "another"}, {"project": "mgpusim", "capabilities": ["labHandoff"]}):
            client.post.return_value = result
            with self.assertRaises(ValueError):
                task_api.check_access(client, "ci-info")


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

    def run_cli(self, api, *args, **env):
        settings = dict(GITHUB_SHA="f"*40, VERSION="trial", GITHUB_RUN_ID="12",
                        CALIBRATION_REPORT_CI_TOKEN="ci", **env)
        with patch.dict(os.environ, settings, clear=True), patch("sys.argv", ["task_producer.py", *args]), \
                patch.object(producer, "TaskAPI", return_value=api), \
                redirect_stdout(io.StringIO()) as output, redirect_stderr(io.StringIO()):
            producer.main()
        return dict(line.split("=", 1) for line in output.getvalue().splitlines())

    def test_dual_device_submission_is_replayable_and_keeps_all_launches(self):
        uploads = []
        def post(action, data):
            if action == "ci-info":
                return {"project": "mgpusim", "capabilities": ["workerRunKeys", "labHandoff"]}
            uploads.append((action, data))
            return dict(run=data["run"], published=True, submitted=2, state="running", remainingGeneral=2,
                        queued=2, total=2, active=0, succeeded=0, failed=0, cancelled=0)

        def reference(key):
            return {"series": [row(key.split("-")[1])]}

        api = Mock()
        api.post.side_effect = post
        files = {"source.tar.gz": {"url": "https://example.org/source", "sha256": "a"*64}}
        with patch.object(producer.workflow, "pool_reference", side_effect=reference), \
                patch.object(producer.task_executor, "input_files", return_value=files):
            for _ in range(2):
                outputs = self.run_cli(api, "plan", "--device", "both", "--sample-memory", "example=9000")
        self.assertEqual(json.loads(outputs["slots"]), [1, 2, 3, 4])
        self.assertEqual(outputs["failed"], "false")
        self.assertEqual(uploads[:8], uploads[8:])
        for i, device in enumerate(("mi300x", "mi355x")):
            create, submit, publish, status = uploads[i*4:(i+1)*4]
            self.assertEqual([create[0], submit[0], publish[0], status[0]], ["create", "submit", "publish", "status"])
            self.assertEqual(create[1]["logicalRun"], "preview-12")
            self.assertEqual(create[1]["device"], device.upper())
            self.assertEqual(create[1]["total"], 2)
            first, second = submit[1]["tasks"]
            self.assertEqual(first["work"]["resources"], {"cores": 1, "diskMb": 8192, "memoryMb": 9000})
            self.assertEqual([p["values"] for p in second["points"]],
                             [{device: 41, "mgpusim": None}, {device: 47, "mgpusim": None}])
            self.assertEqual([p["launch"]["index"] for p in second["points"]], [1, 2])
            self.assertEqual(second["points"][0]["non_scaling_params"]["special"], producer.workflow.UNSPECIFIED)
            self.assertNotIn("statuses", first["points"][0])

    def test_gate_observes_hosted_eligibility_and_round_limit(self):
        api = Mock()
        key = "mgpusim-mi300x-v5.8.2"
        summary = dict(run=key, published=True, submitted=100, state="running", remainingGeneral=95,
                       total=100, queued=100, active=0, succeeded=0, failed=0, cancelled=0)
        api.post.side_effect = lambda action, data: (summary if action == "status" else
            {"project": "mgpusim", "capabilities": ["workerRunKeys", "labHandoff"]})
        for count, current, expected in [(95, 1, 40), (3, 1, 3), (0, 2, 0), (2, 8, 0)]:
            summary["remainingGeneral"] = count
            got = self.run_cli(api, "gate", "--round", str(current), RUN_KEYS=json.dumps([key]))
            self.assertEqual(len(json.loads(got["slots"])), expected)
        summary.update(failed=1, queued=99)
        with self.assertRaises(SystemExit):
            self.run_cli(api, "finalize", RUN_KEYS=json.dumps([key]))

    def test_release_partial_plan_keeps_available_device_and_marks_final_failure(self):
        ci = Mock()
        summary = dict(run="mgpusim-mi355x-v5.8.2", state="running", published=True, remainingGeneral=1,
                       submitted=1, total=1, queued=1, active=0, succeeded=0, failed=0, cancelled=0)
        ci.post.side_effect = lambda action, data: (summary if action == "status" else
            {"project": "mgpusim", "capabilities": ["workerRunKeys", "labHandoff"]})
        with patch.object(producer, "publish", side_effect=[task_api.TaskAPIError("submit", 409), summary]):
            got = self.run_cli(ci, "plan", "--device", "both", TAG="v5.8.2")
        self.assertEqual(got["failed"], "true")
        self.assertEqual(json.loads(got["run_keys"]), [summary["run"]])
        self.assertEqual(got["slots"], "[1]")
        with self.assertRaises(SystemExit):
            self.run_cli(ci, "finalize", RUN_KEYS=got["run_keys"], PLAN_FAILED="true")
        self.run_cli(ci, "cancel", RUN_KEYS=got["run_keys"])
        ci.post.assert_called_with("cancel", {"run": summary["run"]})

    def test_cancel_rejects_empty_or_foreign_run_keys(self):
        ci = Mock()
        ci.post.return_value = {"project": "mgpusim", "capabilities": ["workerRunKeys", "labHandoff"]}
        for keys in ([], ["foreign"], ["mgpusim-mi300x-release", "other"]):
            with self.assertRaises(ValueError):
                self.run_cli(ci, "cancel", RUN_KEYS=json.dumps(keys))
        self.assertEqual([call.args[0] for call in ci.post.call_args_list], ["ci-info"] * 3)
