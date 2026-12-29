from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase
from unittest.mock import patch
import json
import subprocess
import sys
import time
import uuid

import relay


class Delivery(TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name) / "test.sqlite"
        self.db = relay.open_db(self.path)
        self.addCleanup(lambda: self.db.close())
        self.pdf = b"%PDF-fixture"
        self.job = str(uuid.uuid4())
        self.owner = "a" * 64
        self.sent = []
        self.device = "fixture.invalid"

    def submit(self, send=None, render=None):
        return relay.submit(self.db, self.job, self.owner, sha256(self.pdf).hexdigest(),
                            int(time.time()) + 90, self.pdf, render or (lambda _: b"proof"), send or (lambda payload, until: self.sent.append(payload) is None))

    def test_renderer_has_no_network(self):
        if sys.platform != "linux":
            self.skipTest("Linux renderer only")
        subprocess.run([sys.executable, "-c", """
import socket, render_c
render_c.offline()
try:
    socket.socket()
except PermissionError:
    pass
else:
    raise AssertionError("socket creation allowed")
"""], cwd=Path(__file__).parent, check=True, timeout=5)

    def test_restart_and_replay(self):
        self.assertEqual(self.submit(), "sent")
        self.db.close()
        self.db = relay.open_db(self.path)
        self.assertEqual(self.submit(), "sent")
        self.assertEqual(self.sent, [b"proof"])
        self.assertEqual(relay.receipt(self.db, self.job, "b"*64), "not_found")
        self.pdf += b"-other"
        with self.assertRaises(ValueError):
            self.submit()

    def test_lost_response(self):
        def interrupted(payload, until):
            self.sent.append(payload)
            raise TimeoutError()
        self.assertEqual(self.submit(interrupted), "unknown")
        self.assertEqual(self.submit(), "unknown")
        original = self.job
        self.job = str(uuid.uuid4())
        self.assertEqual(self.submit(), "unknown")
        self.assertEqual(relay.receipt(self.db, self.job, self.owner), "unknown")
        self.assertEqual(self.db.execute("SELECT original FROM jobs WHERE id=?", (self.job,)).fetchone(), (original,))
        self.assertEqual(self.sent, [b"proof"])

    def test_expiry_during_connect(self):
        with patch("relay.socket.create_connection") as connect, patch("relay.time.time", side_effect=[100, 102]):
            self.assertFalse(relay.Relay.send_job(self, b"proof", 101))
            connect.assert_called_once_with((self.device, 9100), timeout=1)
            connect.return_value.__enter__.return_value.sendall.assert_not_called()

    def test_render_failure(self):
        with patch("relay.subprocess.run") as cmd:
            cmd.return_value.stdout = b"unverified"
            self.assertEqual(self.submit(render=relay.render_c), "failed")
        self.assertEqual(self.submit(), "failed")
        self.assertEqual(self.sent, [])

    def test_expiry_and_hash(self):
        for until, digest in [(0, sha256(self.pdf).hexdigest()), (time.time()+60, "a"*64)]:
            with self.assertRaises(ValueError):
                relay.submit(self.db, self.job, self.owner, digest, until, self.pdf, bytes, self.sent.append)
        self.assertEqual(self.sent, [])


class Profile(TestCase):
    fixture = relay.renderer.TRAY

    def test_endpoints(self):
        env = dict(PRINT_BIND="100.64.0.1", PRINT_BASTION="100.64.0.2", PRINT_DEVICE="10.1.2.3")
        self.assertEqual([str(ip) for ip in relay.endpoints(env)], ["100.64.0.1", "10.1.2.3", "100.64.0.2"])
        for bad in (dict(PRINT_BIND="0.0.0.0"), dict(PRINT_BIND="10.1.2.3"),
                    dict(PRINT_BASTION="100.64.0.1"), dict(PRINT_DEVICE="100.64.0.3")):
            with self.assertRaises(ValueError):
                relay.endpoints({**env, **bad})

    def test_paper(self):
        tray = dict(PhysicalNum=3, LogicalNum=3, MediumSize="A3", Color="WHITE", MediumType="lightWeight",
                    Direction="SEF", Status="READY", Remaining=1)
        device = "10.0.0.9"
        def verify(trays):
            with patch("relay.http.client.HTTPConnection") as http:
                response = http.return_value.getresponse.return_value
                response.status = 200
                response.read.side_effect = [json.dumps(data) for data in (
                    dict(ExposingProductName="Apeos C4571", FinisherName="GC"),
                    dict(IPv4PrimaryAddress=device, DeviceStatus="READY"),
                    dict(SoftwareVersions=[dict(Name="Finisher C ROM"), dict(Name="Booklet ROM")]),
                    dict(PaperTrays=trays))]
                relay.verify_paper(device)
        verify([tray])
        for trays in ([tray, dict(tray, PhysicalNum=2)], [dict(tray, Remaining=0)],
                      [dict(tray, Direction="LEF")], [dict(tray, LogicalNum=2)]):
            with self.assertRaises(ValueError):
                verify(trays)

    def test_parser(self):
        c = relay.renderer
        body = b") HP-PCL XL;1;1;Fixture\nA"
        for side in (0, 1, 0, 1):
            body += bytes([192, 0, 248, 40, 192, 5, 248, 37, 192, 19, 248, 38,
                           192, 0, 248, 53, 192, side, 248, 54, 67, 251, 2, 67, 68, 98, 193, 1, 0, 248, 49, 68])
        raw = c.header(self.fixture) + body + b"IB" + c.END
        c.validate(raw, self.fixture)
        for altered in [raw.replace(b"\xc0\x13\xf8&", b"\xc0\x01\xf8&", 1),
                        raw.replace(b"LEF", b"SEF"), raw.replace(b"TRCH=OFF", b"TRCH=ON"),
                        raw.replace(b"SPSE=OFF", b"SPSE=AUTO"),
                        raw.replace(c.ENTER, b"@PJL SET STAPLE=ON\r\n"+c.ENTER),
                        raw.replace(b"\xc0\x01\xf86", b"\xc0\x00\xf86"), raw + raw]:
            with self.assertRaises(ValueError):
                c.validate(altered, self.fixture)
