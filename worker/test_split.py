"""Exercise the native argv and file contract with a local synthetic stub."""
import hashlib
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import worker
from test_worker import claim, receipt


class Split(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = root = Path(directory.name).resolve()
        self.script = root / "media_pipeline.py"
        # No subprocess can call a provider or touch a real pipeline in this test.
        self.script.write_text("""
from pathlib import Path
import json, os, sys
mode, a, manifest, b, folder = sys.argv[1:]
assert a == "--manifest" and b == "--output" and sys.flags.isolated and sys.flags.no_site
assert "HHC_WORKER_TOKEN" not in os.environ
doc = json.loads(Path(manifest).read_bytes())
assert Path(doc["source"]).read_bytes() == b"synthetic recording"
out = Path(folder)
if mode == "export":
    out.mkdir()
    for track in doc["tracks"]:
        (out / f"{track['order']:02d}-{track['speaker']}-{track['transcriber']}.mp3").write_bytes(b"fixture")
else:
    assert mode == "validate" and len(list(out.glob("*.mp3"))) == len(doc["tracks"])
    (out.parent / "validated").touch()
""", encoding="utf-8")
        self.video = root / "silent.wav"
        self.video.write_bytes(b"synthetic recording")
        for tool in ["ffmpeg.exe", "ffprobe.exe"]:
            (root / tool).write_bytes(b"placeholder")
        self.segments = [{"start": 0, "end": 2}]
        self.track = dict(order=1, speaker="TestA", transcriber="TestB", segments=self.segments)
        self.doc = dict(date="20990104", source="silent.wav", tail_seconds=0, tracks=[self.track])
        self.manifest = root / "synthetic.json"
        self.reports = []
        env = patch.dict(os.environ, dict(HHC_WORKER_BIN=str(root), HHC_WORKER_SCRIPT=str(self.script),
                                          HHC_WORKER_TOKEN="must-not-be-forwarded"))
        pin = patch.object(worker, "PIPELINE", hashlib.sha256(self.script.read_bytes()).hexdigest())
        for item in [env, pin]:
            item.start()
            self.addCleanup(item.stop)

    def approve(self):
        self.manifest.write_text(json.dumps(self.doc))
        self.source = worker.prepare(self.root, self.manifest)
        return self.source

    def api(self, data=None):
        if data is None:
            return {**claim(), "sourceId": self.source}
        self.reports.append(data)

    def test_run_once(self):
        original = self.approve()
        self.assertEqual(self.approve(), original)
        worker.poll(self.root, self.api, worker.split)
        self.assertTrue((self.root / claim()["jobId"] / "validated").is_file())
        self.assertEqual(self.reports, [receipt("running"), receipt("running"), receipt("completed", 1)])
        with patch("worker.invoke") as invoke:
            worker.poll(self.root, self.api, worker.split)
            invoke.assert_not_called()

    def test_matroska_audio_approval(self):
        for name in ("silent.mka", "silent.MKA"):
            with self.subTest(name=name):
                media = self.root / name
                media.write_bytes(self.video.read_bytes())
                self.doc["source"] = name
                source = self.approve()
                self.doc["source"] = str(media)
                self.assertEqual(self.approve(), source)
        media = self.root / "silent.flac"
        media.write_bytes(self.video.read_bytes())
        self.doc["source"] = str(media)
        with self.assertRaises(ValueError):
            self.approve()

    def test_manifest_restrictions(self):
        original = self.doc.copy()
        for changed in ({"source": "../other.wav"}, {"url": "bad"}, {"tracks": []},
                        {"tail_seconds": float("nan")}, {"date": "20990231"},
                        {"tracks": [{**self.track, "transcriber": "../out"}]},
                        {"tracks": [{**self.track, "speaker": "x:ads"}]},
                        {"tracks": [{**self.track, "order": True}]},
                        {"tracks": [{**self.track, "segments": self.segments * 2}]}):
            self.doc = {**original, **changed}
            with self.subTest(changed=changed), self.assertRaises(ValueError):
                self.approve()

    def test_approval_binds_all_inputs(self):
        source = self.approve()
        for path in (self.video, self.script, self.root / "ffprobe.exe", self.root / "ffmpeg.exe",
                     self.root / (source + ".json")):
            with self.subTest(path=path.name):
                old = path.read_bytes()
                path.write_bytes(old + b"changed")
                with self.assertRaises(worker.Rejected), patch("worker.invoke") as invoke:
                    worker.split(self.root, self.api(), lambda *args: None)
                invoke.assert_not_called()
                path.write_bytes(old)

    def test_never_overwrite(self):
        self.approve()
        old = self.root / claim()["jobId"]
        old.mkdir()
        worker.poll(self.root, self.api, worker.split)
        self.assertEqual(self.reports[-1], receipt("failed"))
        self.assertFalse(list(old.iterdir()))

    def test_expiry_during_validation(self):
        self.approve()
        job = self.api()
        with patch("worker.time.time", return_value=job["expiresAt"]), patch("worker.invoke") as invoke:
            with self.assertRaises(worker.Rejected):
                worker.split(self.root, job, lambda *args: None)
        invoke.assert_not_called()

    def test_unexpected_output_rejected(self):
        self.approve()

        def extra(script, tools, command, manifest, out, pulse):
            if command == "export":
                out.mkdir()
                (out / "other.txt").touch()

        with patch("worker.invoke", side_effect=extra):
            worker.poll(self.root, self.api, worker.split)
        self.assertEqual(self.reports[-1], receipt("failed"))


if __name__ == "__main__":
    unittest.main()
