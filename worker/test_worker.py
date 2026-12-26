"""Synthetic fixtures only. No network, credentials or real recordings."""
from contextlib import closing
from email.message import Message
import json
import os
import subprocess
from pathlib import Path
import sqlite3
import tempfile
import time
import unittest
from unittest.mock import Mock, patch

import worker


def claim():
    return dict(jobId="56205c31-237f-40db-80b5-e713317b598c", tool=worker.TOOL,
                sourceId="a" * 64, expiresAt=int(time.time()) + 900)


def receipt(state, count=0):
    return dict(jobId=claim()["jobId"], state=state, count=count)


class Worker(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.reports = []

    def api(self, data=None):
        if data is None:
            return claim()
        self.reports.append(data)

    def test_local_only(self):
        for bad in (Path("relative.mp4"), self.root / ".."):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                worker.local(bad)
        media = self.root / "media"
        media.mkdir()
        link = self.root / "junction"
        try:
            link.symlink_to(media, target_is_directory=True)
        except OSError:
            self.skipTest("symlink creation requires privilege")
        with self.assertRaises(ValueError):
            worker.local(link)

    def test_no_poll_if_containment_fails(self):
        with patch("worker.sys", version_info=(3, 13), argv=["worker.py", "run"]), \
                patch("worker.os", environ={"HHC_WORKER_ROOT": str(self.root)}) as os_api, \
                patch("worker.local", return_value=self.root), patch("worker.poll") as poll, \
                patch("worker.contain_process_tree", side_effect=OSError()), self.assertRaises(OSError):
            os_api.name = "nt"
            worker.main()
        poll.assert_not_called()

    @patch("worker.subprocess.Popen")
    def test_contained_worker_exits_on_lost_heartbeat(self, popen):
        proc = popen.return_value.__enter__.return_value
        proc.wait.side_effect = subprocess.TimeoutExpired("synthetic", 2)
        with patch("worker._job_handle", 123), patch("worker.os._exit", side_effect=SystemExit) as stop, \
                self.assertRaises(SystemExit):
            worker.invoke(self.root / "split.py", self.root, "export",
                          self.root / "input.json", self.root / "out", Mock(side_effect=ConnectionError()))
        stop.assert_called_once_with(70)
        proc.kill.assert_not_called()

    @patch("worker.subprocess.Popen")
    def test_timeout_aborts_without_secrets(self, popen):
        proc = popen.return_value.__enter__.return_value
        proc.wait.side_effect = subprocess.TimeoutExpired("synthetic", 2)
        proc.poll.return_value = None
        pulse = Mock(side_effect=ConnectionError())
        with patch.dict(os.environ, {"HHC_WORKER_TOKEN": "private", "OTHER_SECRET": "test"}), \
                self.assertRaises(ConnectionError):
            worker.invoke(self.root / "split.py", self.root, "export",
                          self.root / "input.json", self.root / "out", pulse)
        proc.kill.assert_called_once()
        env = popen.call_args.kwargs["env"]
        self.assertNotIn("HHC_WORKER_TOKEN", env)
        self.assertNotIn("OTHER_SECRET", env)
        self.assertNotIn("shell", popen.call_args.kwargs)

    def test_scoped_contract(self):
        for changed in ({"jobId": "../job"}, {"sourceId": "x" * 64}, {"sourceId": "A" * 64},
                        {"tool": "powershell"}, {"path": "C:\\secret"},
                        {"expiresAt": True}, {"expiresAt": int(time.time())},
                        {"expiresAt": int(time.time()) + 1200}):
            with self.subTest(changed=changed), self.assertRaises(ValueError):
                worker.poll(self.root, lambda: {**claim(), **changed}, self.fail)

    @patch("worker.http.client.HTTPSConnection")
    def test_fixed_https_and_no_redirect(self, connect):
        conn = connect.return_value
        response = conn.getresponse.return_value
        response.headers = Message()
        response.headers["content-type"] = "application/json; charset=utf-8"
        token = "a" * 43
        with self.assertRaises(ValueError):
            worker.exchange("bad")
        connect.assert_not_called()
        response.status = 302
        with self.assertRaises(ValueError):
            worker.exchange(token)
        conn.request.assert_called_once_with("POST", "/hhc/worker/v1/claim", "{}", {
            "Content-Type": "application/json", "Authorization": "Bearer " + token})
        self.assertEqual(connect.call_args.args, ("ai.alive.org.tw",))
        self.assertTrue(connect.call_args.kwargs["context"].check_hostname)
        response.status = 200
        for bad in (b'{"tool":"x",' + json.dumps(claim()).encode()[1:], b' ' * 1025 + b'{}'):
            response.read.return_value = bad
            with self.assertRaises(ValueError):
                worker.exchange(token)
        valid = claim()
        response.read.return_value = json.dumps(valid).encode()
        self.assertEqual(worker.exchange(token), valid)
        with self.assertRaises(ValueError):
            worker.exchange(token, receipt("running"))
        response.status = 204
        self.assertIsNone(worker.exchange(token))
        self.assertIsNone(worker.exchange(token, receipt("failed")))
        self.assertEqual(conn.request.call_args.args[1], "/hhc/worker/v1/report")

    def test_exclusive_claim(self):
        with closing(worker.journal(self.root)):
            with self.assertRaises(sqlite3.OperationalError):
                worker.poll(self.root, self.fail, self.fail)

    def test_report_failure_retries_only_receipt(self):
        def offline(data=None):
            if data == receipt("completed", 3):
                raise ConnectionError()
            return self.api(data)

        work = Mock(return_value=3)
        with self.assertRaises(ConnectionError):
            worker.poll(self.root, offline, work)
        worker.poll(self.root, lambda data=None: self.reports.append(data) if data else None, work)
        self.assertEqual(self.reports, [receipt("running"), receipt("completed", 3)])
        worker.poll(self.root, self.api, work)
        self.assertEqual(self.reports[-1], receipt("completed", 3))
        work.assert_called_once()
        with self.assertRaises(ValueError):
            worker.poll(self.root, lambda: {**claim(), "sourceId": "b" * 64}, work)

    def test_crash_is_unknown_on_restart(self):
        with self.assertRaises(KeyboardInterrupt):
            worker.poll(self.root, self.api, Mock(side_effect=KeyboardInterrupt()))
        worker.poll(self.root, self.api, self.fail)
        self.assertEqual(self.reports, [receipt("running"), receipt("unknown"), receipt("unknown")])

    def test_no_start_without_ack(self):
        def deny(data=None):
            if data == receipt("running"):
                raise PermissionError()
            return self.api(data)

        work = Mock()
        worker.poll(self.root, deny, work)
        work.assert_not_called()
        self.assertEqual(self.reports, [receipt("unknown")])

    def test_bad_input_is_final(self):
        worker.poll(self.root, self.api, Mock(side_effect=worker.Rejected()))
        self.assertEqual(self.reports, [receipt("running"), receipt("failed")])

    def test_heartbeat_and_lease(self):
        def run(root, job, pulse):
            pulse()
            pulse()
            pulse()
            return 1

        with patch("worker.time.monotonic", side_effect=[0, 0, 29, 30, 150]):
            worker.poll(self.root, self.api, run)
        self.assertEqual(self.reports, [receipt("running"), receipt("running"), receipt("unknown")])


if __name__ == "__main__":
    unittest.main()
