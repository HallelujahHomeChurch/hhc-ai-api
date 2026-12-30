"""No device, live HTTP client, shell or spooler."""
from email.message import Message
import hashlib
import json
import os
import subprocess
import time
from unittest.mock import patch
import unittest

import test_worker
import worker

PDF = b"%PDF-test"
PROFILE = "c" * 64


def job():
    return {**test_worker.claim(), "tool":worker.PRINT, "expiresAt":int(time.time()) + 100,
            "color":"color", "mode":"a3_short", "profile":PROFILE, "guard":"d"*64,
            "pages":3, "sha256":hashlib.sha256(PDF).hexdigest()}


class Print(unittest.TestCase):
    setUp = test_worker.Worker.setUp

    def api(self, data=None):
        if data is None:
            return self.job
        self.reports.append(data)
        if data.get("state") == "running":
            self.assertEqual(data["print"], self.job["sourceId"])
            return PDF

    def run_once(self):
        with patch("worker.print_profile", return_value={}):
            worker.poll(self.root, self.api, self.fail, PROFILE)

    @patch("worker.print_a3")
    def test_dispatch_once_and_new_approval(self, send):
        self.job = job()
        self.run_once()
        self.run_once()
        send.assert_called_once_with(self.job, {}, PDF)
        self.assertEqual(self.reports[-1], test_worker.receipt("completed", 1))
        self.job = dict(self.job, jobId="56205c31-237f-40db-80b5-e713317b599d",
                        sourceId="b"*64, mode="a3", color="mono")
        self.run_once()
        self.assertEqual(send.call_count, 2)

    @patch("worker.print_a3", side_effect=TimeoutError)
    def test_unknown_blocks_new_id(self, send):
        self.job = job()
        self.run_once()
        self.assertEqual(self.reports[-1], test_worker.receipt("unknown"))
        self.job = dict(self.job, jobId="56205c31-237f-40db-80b5-e713317b599d", sourceId="b"*64)
        self.run_once()
        self.assertEqual(send.call_count, 1)
        self.assertEqual(self.reports[-1]["state"], "failed")

    @patch("worker.print_a3")
    def test_fixed_contract(self, send):
        for wrong in (dict(mode="set"), dict(copies=2), dict(profile="a"*64), dict(pages=13),
                      dict(guard=""), dict(queue="new"), dict(url="https://invalid"),
                      dict(color="auto"), dict(expiresAt=int(time.time())+121)):
            with self.assertRaises(ValueError):
                worker.validate({**job(), **wrong}, PROFILE)
        with self.assertRaises(ValueError):
            worker.validate(job())
        self.job = dict(job(), sha256="e"*64)
        self.run_once()
        send.assert_not_called()
        self.assertEqual(self.reports[-1], test_worker.receipt("failed"))

    @patch("worker.http.client.HTTPSConnection")
    def test_one_pdf_response(self, connect):
        conn = connect.return_value
        response = conn.getresponse.return_value
        response.headers = Message()
        response.status = 200
        response.headers["Content-Type"] = "application/pdf"
        response.headers["Content-Length"] = str(len(PDF))
        response.read.return_value = PDF
        report = dict(test_worker.receipt("running"), print="a"*64)
        response.headers["X-Job"] = report["jobId"]
        self.assertEqual(worker.exchange("a"*43, report, PROFILE), PDF)
        self.assertEqual(conn.request.call_args.args[1], "/hhc/worker/v1/report")
        response.read.return_value = PDF[:-1]
        with self.assertRaises(ValueError):
            worker.exchange("a"*43, report, PROFILE)
        response.headers.replace_header("Content-Length", str(9 << 20))
        with self.assertRaises(ValueError):
            worker.exchange("a"*43, report, PROFILE)
        self.assertEqual(response.read.call_count, 2)

    @patch("worker.subprocess.run")
    def test_profile_script_and_deadline(self, run):
        # Only a synthetic script; never launch the real adapter in tests.
        script = self.root / "print_a3.ps1"
        script.write_bytes(b"test")
        device = dict(host="TEST",queue="test",ip="192.168.2.3",mac="00-11-22-33-44-55",
                      driver="a"*64, acceptance="b"*64, validUntil=int(time.time()) + 500,
                      modes=["a3_short:color"],script=hashlib.sha256(b"test").hexdigest())
        raw = json.dumps(device).encode()
        (self.root / "print-a3.json").write_bytes(raw)
        j = dict(job(),profile=hashlib.sha256(raw).hexdigest())
        with patch.object(worker, "__file__", str(self.root/"worker.py")), \
                patch.dict(os.environ, COMPUTERNAME="TEST", SystemRoot=str(self.root)), \
                patch.object(subprocess,"CREATE_NO_WINDOW",0,create=True):
            self.assertEqual(worker.print_profile(j), device)
            for lpr in (None, {}, dict(queue="", byteCount=True), dict(queue="test", byteCount=0),
                        dict(queue="test", byteCount=True, port=515)):
                invalid = json.dumps(dict(device, lpr=lpr)).encode()
                (self.root / "print-a3.json").write_bytes(invalid)
                with self.assertRaises(worker.Rejected):
                    worker.print_profile(dict(j, profile=hashlib.sha256(invalid).hexdigest()))
            device["lpr"] = dict(queue="test", byteCount=False)
            raw = json.dumps(device).encode()
            (self.root / "print-a3.json").write_bytes(raw)
            j["profile"] = hashlib.sha256(raw).hexdigest()
            run.return_value.returncode = 0
            worker.print_a3(j, worker.print_profile(j), PDF)
            self.assertTrue(run.call_args.kwargs["input"].endswith(PDF))
            run.side_effect = OSError
            with self.assertRaises(RuntimeError):
                worker.print_a3(j, worker.print_profile(j), PDF)
            for change in (dict(expiresAt=1),dict(color="mono"),dict(profile=PROFILE)):
                with self.assertRaises(worker.Rejected):
                    worker.print_a3(dict(j,**change), worker.print_profile(dict(j,**change)), PDF)
            script.write_bytes(b"changed")
            with self.assertRaises(worker.Rejected):
                worker.print_a3(j, worker.print_profile(j), PDF)
            self.assertEqual(run.call_count, 2)
