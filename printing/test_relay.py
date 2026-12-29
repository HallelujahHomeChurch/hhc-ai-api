from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase
from unittest.mock import patch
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

    def submit(self, send=None, render=None):
        return relay.submit(self.db, self.job, self.owner, sha256(self.pdf).hexdigest(),
                            int(time.time()) + 90, self.pdf, render or (lambda _: b"proof"), send or self.sent.append)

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
        def interrupted(payload):
            self.sent.append(payload)
            raise TimeoutError()
        self.assertEqual(self.submit(interrupted), "unknown")
        self.assertEqual(self.submit(), "unknown")
        self.job = str(uuid.uuid4())
        self.assertEqual(self.submit(), "unknown")
        self.assertEqual(self.sent, [b"proof"])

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
    # Sentinel codes are only used with synthetic operator streams.
    fixture = (254, ("PAPERDIRECTION=SEF", 'JOBATTR="@SPSE=FIXTURE"', 'JOBATTR="@TRCH=FIXTURE"'))

    def test_parser(self):
        c = relay.renderer
        body = b") HP-PCL XL;1;1;Fixture\nA"
        for side in (0, 1, 0, 1):
            body += bytes([192, 0, 248, 40, 192, 5, 248, 37, 192, 254, 248, 38,
                           192, 0, 248, 53, 192, side, 248, 54, 67, 251, 2, 67, 68, 98, 193, 1, 0, 248, 49, 68])
        raw = c.header(self.fixture) + body + b"IB" + c.END
        c.validate(raw, self.fixture)
        for altered in [raw.replace(b"\xc0\xfe\xf8&", b"\xc0\x01\xf8&", 1),
                        raw.replace(b"SEF", b"LEF"), raw.replace(b"TRCH=FIXTURE", b"TRCH=ON"),
                        raw.replace(b"SPSE=FIXTURE", b"SPSE=AUTO"),
                        raw.replace(c.ENTER, b"@PJL SET STAPLE=ON\r\n"+c.ENTER),
                        raw.replace(b"\xc0\x01\xf86", b"\xc0\x00\xf86"), raw + raw]:
            with self.assertRaises(ValueError):
                c.validate(altered, self.fixture)
