"""Opt-in local smoke check using a synthetic recording and the installed skill."""
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import time
import uuid
import wave


def check_shutdown(folder, forced):
    """Only our synthetic worker, its Python child and a sleeping grandchild."""
    script = folder / "probe.py"
    held = folder / "held"
    script.write_text("""
import subprocess, sys
subprocess.run([sys.executable, "-I", "-B", "-S", "-c",
                "import time; f=open('held','xb'); time.sleep(45)"], timeout=50)
""", encoding="ascii")
    runner = """
from pathlib import Path
import runpy, sys
worker = runpy.run_path(sys.argv[1])
worker["contain_process_tree"]()
root = Path.cwd()
def pulse():
    if (root / "disconnect").exists():
        raise ConnectionError()
worker["invoke"](root / "probe.py", root, "export", root / "unused", root / "out", pulse)
"""
    cmd = [sys.executable, "-I", "-B", "-S", "-X", "utf8", "-c", runner,
           str(Path(__file__).with_name("worker.py"))]
    with subprocess.Popen(cmd, cwd=folder, stdin=subprocess.DEVNULL,
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as probe:
        try:
            deadline = time.monotonic() + 12
            while not held.exists():
                if time.monotonic() >= deadline or probe.poll() is not None:
                    raise RuntimeError()
                time.sleep(.05)
            # A live grandchild holds its file without FILE_SHARE_DELETE.
            try:
                held.unlink()
            except PermissionError:
                pass
            else:
                raise RuntimeError()
            if forced:
                probe.kill()
            else:
                (folder / "disconnect").touch()
            code = probe.wait(timeout=8)
            if (forced and code == 0) or (not forced and code != 70):
                raise RuntimeError()
        finally:
            if probe.poll() is None:
                probe.kill()
    deadline = time.monotonic() + 4
    while True:
        try:
            held.unlink()
            break
        except PermissionError:
            if time.monotonic() >= deadline:
                raise
            time.sleep(.05)


def main():
    if os.name != "nt" or sys.version_info[:2] != (3, 13) or not sys.flags.isolated:
        raise RuntimeError()
    os.environ.pop("HHC_WORKER_TOKEN", None)
    worker = runpy.run_path(str(Path(__file__).with_name("worker.py")))
    worker["contain_process_tree"]()
    root = worker["local"](Path(os.environ["HHC_WORKER_ROOT"]))
    with tempfile.TemporaryDirectory(dir=root, prefix="smoke-") as temp:
        folder = Path(temp)
        for forced in (False, True):
            probe = folder / ("forced" if forced else "disconnect")
            probe.mkdir()
            check_shutdown(probe, forced)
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
    print("PASS: worker termination, heartbeat loss, native export, validation and replay. "
          "Two synthetic MP3s. No API calls.")


if __name__ == "__main__":
    try:
        main()
    except Exception:
        sys.exit("Native worker check failed. Check the pinned pipeline, tools and local access.")
