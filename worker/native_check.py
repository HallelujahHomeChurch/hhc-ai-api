"""Opt-in local smoke check using a synthetic recording and the installed skill."""
import os
from pathlib import Path
import runpy
import sys
import tempfile
import time
import uuid
import wave


def main():
    if os.name != "nt" or sys.version_info[:2] != (3, 13) or not sys.flags.isolated:
        raise RuntimeError()
    os.environ.pop("HHC_WORKER_TOKEN", None)
    worker = runpy.run_path(str(Path(__file__).with_name("worker.py")))
    root = worker["local"](Path(os.environ["HHC_WORKER_ROOT"]))
    with tempfile.TemporaryDirectory(dir=root, prefix="smoke-") as temp:
        folder = Path(temp)
        with wave.open(str(folder / "silent.wav"), "wb") as audio:
            audio.setparams((1, 2, 44100, 0, "NONE", "not compressed"))
            audio.writeframes(bytes(44100 * 2 * 4))
        doc = {"date": "20990104", "source": "silent.wav", "tail_seconds": 0,
               "tracks": [{"order": n, "speaker": "TestA", "transcriber": "TestB",
                           "segments": [{"start": (n - 1) * 2, "end": n * 2}]} for n in (1, 2)]}
        manifest = folder / "synthetic.json"
        manifest.write_bytes(worker["encode"](doc))
        source = worker["prepare"](folder, manifest)
        job = dict(jobId=str(uuid.uuid4()), sourceId=source, tool=worker["TOOL"],
                   expiresAt=int(time.time()) + 900)
        reports = []

        def offline(data=None):
            if data is None:
                return job
            reports.append(data)

        worker["poll"](folder, offline, worker["split"])
        expected = dict(jobId=job["jobId"], state="completed", count=2)
        if not reports or reports[-1] != expected:
            raise RuntimeError()
        reports.clear()
        worker["poll"](folder, offline, worker["split"])
        if reports != [expected]:
            raise RuntimeError()
    print("PASS: native export, validation and replay. Two synthetic MP3s. No API calls.")


if __name__ == "__main__":
    try:
        main()
    except Exception:
        sys.exit("Native worker check failed. Check the pinned pipeline, tools and local access.")
