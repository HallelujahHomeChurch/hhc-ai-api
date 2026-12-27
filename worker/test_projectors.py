"""Synthetic inventory, HTTPS and PJLink. No device traffic."""
from email.message import Message
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import MagicMock, call, patch

import worker

LEFT = dict(ip="10.0.0.101", mac="02" + "01"*5)
CENTER = dict(ip="10.0.0.102", mac="02" + "02"*5)
UNKNOWN = dict(l200="unavailable", l635="unavailable")
HELLO = b"PJLINK 0\r%1INF1=EPSON\r%1INF2=EPSON "
QUESTIONS = [call(b"%1INF1 ?\r"), call(b"%1INF2 ?\r"), call(b"%1POWR ?\r")]


def socket_reply(data):
    conn = MagicMock()
    conn.__enter__.return_value = conn
    conn.recv.side_effect = [bytes([c]) for c in data] + [b""]
    return conn


class Projectors(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name).resolve() / "projectors.json"
        def start(mock):
            self.addCleanup(mock.stop)
            return mock.start()

        start(patch("worker.__file__", str(self.path.with_name("worker.py"))))
        self.connect = start(patch("worker.socket.create_connection"))
        self.arp = start(patch("worker.neighbor", return_value=LEFT["mac"]))
        self.path.write_text(json.dumps({"l200": LEFT}))

    def test_only_fixed_questions(self):
        self.path.write_text(json.dumps({"l200": LEFT, "l635": CENTER}))
        for i, state in enumerate(("standby", "on", "cooling", "warming", "unavailable")):
            self.arp.side_effect = [LEFT["mac"], CENTER["mac"]]
            left = socket_reply(HELLO + b"L200SW\r%1POWR=" + str(i).encode() + b"\r")
            center = socket_reply(HELLO + b"L635SU/L630SU\r%1POWR=1\r")
            self.connect.side_effect = [left, center]
            self.assertEqual(worker.projectors(), dict(l200=state, l635="on"))
            self.assertEqual(self.connect.call_args_list[-2:], [
                call((d["ip"], 4352), timeout=2) for d in (LEFT, CENTER)])
            for conn in (left, center):
                self.assertEqual(conn.sendall.call_args_list, QUESTIONS)

    def test_wrong_neighbor_no_connection_and_refused_is_unknown(self):
        self.path.write_text(json.dumps({"l200": LEFT, "l635": CENTER}))
        self.connect.side_effect = ConnectionRefusedError()
        self.assertEqual(worker.projectors(), dict(l200="unavailable", l635="mismatch"))
        self.connect.assert_called_once_with((LEFT["ip"], 4352), timeout=2)

    def test_arp_failure_or_timeout_never_opens_socket(self):
        self.arp.side_effect = OSError()
        self.assertEqual(worker.projectors(), UNKNOWN)
        with patch("worker.threading.Thread") as thread:
            thread.return_value.is_alive.return_value = True
            self.assertEqual(worker.projectors(), UNKNOWN)
            thread.return_value.join.assert_called_once_with(3)
        self.connect.assert_not_called()

    def test_untrusted_inventory(self):
        self.path.unlink()
        self.assertEqual(worker.projectors(), UNKNOWN)
        for data in ('{"l200":{}, "l200":{}}', '[]', '{"other":{}}', ' '*1025,
                     *[json.dumps({"l200": dict(LEFT, **bad)}) for bad in (
                         dict(ip="localhost"), dict(ip="127.0.0.1"), dict(ip="169.254.169.254"),
                         dict(ip="::1"), dict(ip="203.0.113.7"), dict(mac="0"*12),
                         dict(mac="f"*12), dict(port=123), dict(command="other"))]):
            self.path.write_text(data)
            self.assertEqual(worker.projectors(), UNKNOWN)
        self.arp.assert_not_called()
        self.connect.assert_not_called()

    def test_identity_auth_and_incomplete_or_slow_reply(self):
        for data, count, state in [(b"PJLINK 1 challenge\r", 0, "auth"),
                                   (b"PJLINK 0\r%1INF1=other\r", 1, "mismatch"),
                                   (HELLO+b"other\r", 2, "mismatch"),
                                   (b"x"*80, 0, "unavailable"), (b"PJLINK 0", 0, "unavailable")]:
            conn = self.connect.return_value = socket_reply(data)
            self.assertEqual(worker.projectors(), dict(UNKNOWN, l200=state))
            self.assertEqual(conn.sendall.call_args_list, QUESTIONS[:count])
        conn = self.connect.return_value = socket_reply(HELLO)
        with patch("worker.time.monotonic", side_effect=[0, 4]):
            self.assertEqual(worker.projectors(), UNKNOWN)
            conn.recv.assert_not_called()

    @patch("worker.http.client.HTTPSConnection")
    @patch("worker.projectors", return_value=UNKNOWN)
    def test_idle_only_and_never_repeat_on_report(self, probe, https):
        conn = https.return_value
        response = conn.getresponse.return_value
        response.status = 204
        token, nonce = "x"*43, "y"*43
        for values in ([], ["short"], [nonce, nonce], ["/"*43], [nonce+", extra"]):
            response.headers = Message()
            for value in values:
                response.headers["X-Projector-Probe"] = value
            worker.exchange(token)
            probe.assert_not_called()
        response.headers = Message()
        response.headers["X-Projector-Probe"] = nonce
        worker.exchange(token, {"state":"running"})
        probe.assert_not_called()
        self.assertIsNone(worker.exchange(token))
        probe.assert_called_once_with()
        args = conn.request.call_args.args
        self.assertEqual(args[1], "/hhc/worker/v1/report")
        self.assertEqual(json.loads(args[2]), dict(UNKNOWN, probe=nonce))
