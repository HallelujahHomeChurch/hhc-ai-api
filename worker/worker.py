"""One outbound-only Laptop-audio poll. All input paths and media stay local."""
from contextlib import closing, ExitStack
from datetime import datetime
import hashlib
import ipaddress
import http.client
import json
import os
from pathlib import Path
import re
import sqlite3
import ssl
import stat
import subprocess
import sys
import time

TOOL = "split-sunday-video-to-mp3"
PRINT = "print-a3-v1"
PIPELINE = "fe17841406f73b5b52cfd927f4879c31cb19b2d3400b6a4feb4fd2d090880c36"
JOB = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}")
SOURCE = re.compile(r"[0-9a-f]{64}")
_job_handle = None


def contain_process_tree():
    """Own a non-inheritable kill-on-close Job handle for this one-shot process."""
    global _job_handle
    import ctypes as c
    from ctypes import wintypes as w

    class BasicLimits(c.Structure):
        _fields_ = [("process_time", c.c_int64), ("job_time", c.c_int64),
                    ("flags", w.DWORD), ("min_ws", c.c_size_t), ("max_ws", c.c_size_t),
                    ("active", w.DWORD), ("affinity", c.c_size_t),
                    ("priority", w.DWORD), ("scheduling", w.DWORD)]

    class ExtendedLimits(c.Structure):
        _fields_ = [("basic", BasicLimits), ("io", c.c_uint64 * 6),
                    ("memory", c.c_size_t * 4)]

    kernel = c.WinDLL("kernel32", use_last_error=True)
    kernel.CreateJobObjectW.argtypes = [c.c_void_p, w.LPCWSTR]
    kernel.CreateJobObjectW.restype = w.HANDLE
    kernel.SetInformationJobObject.argtypes = [w.HANDLE, c.c_int, c.c_void_p, w.DWORD]
    kernel.AssignProcessToJobObject.argtypes = [w.HANDLE, w.HANDLE]
    kernel.CloseHandle.argtypes = [w.HANDLE]
    limits = ExtendedLimits()
    limits.basic.flags = 0x2000  # JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, no breakaway
    handle = kernel.CreateJobObjectW(None, None)
    if not handle:
        raise c.WinError(c.get_last_error())
    # JobObjectExtendedLimitInformation = 9, current process pseudo-handle = -1.
    if not (kernel.SetInformationJobObject(handle, 9, c.byref(limits), c.sizeof(limits))
            and kernel.AssignProcessToJobObject(handle, w.HANDLE(-1))):
        error = c.get_last_error()
        kernel.CloseHandle(handle)
        raise c.WinError(error)
    # The OS must close this last handle at process exit, including forced exit.
    # Child processes inherit membership, never this private handle.
    _job_handle = handle


def require(condition):
    if not condition:
        raise ValueError("invalid worker input")


def unique(pairs):
    fields = dict(pairs)
    require(len(fields) == len(pairs))
    return fields


def validate(job, profile=None):
    require(isinstance(job, dict))
    fields = {"jobId", "sourceId", "tool", "expiresAt"}
    printing = job.get("tool") == PRINT
    if printing:
        fields.update(("guard", "profile", "color", "mode", "pages", "sha256"))
        require(profile and SOURCE.fullmatch(profile) and job["profile"] == profile)
        require(job["color"] in ("color", "mono") and job["mode"] in ("a3", "a3_short"))
        require(type(job["pages"]) is int and 1 <= job["pages"] <= 12)
        require(SOURCE.fullmatch(job["sha256"]) and SOURCE.fullmatch(job["guard"]))
    require(set(job) == fields and (printing or job["tool"] == TOOL))
    require(isinstance(job["jobId"], str) and JOB.fullmatch(job["jobId"]))
    require(isinstance(job["sourceId"], str) and SOURCE.fullmatch(job["sourceId"]))
    require(type(job["expiresAt"]) is int and time.time() < job["expiresAt"] <= time.time() + (120 if printing else 960))


def exchange(token, report=None, profile=None):
    """No caller-provided URLs, proxies, redirects, cookies or diagnostic bodies."""
    require(isinstance(token, str) and re.fullmatch(r"[a-zA-Z0-9_-]{43}", token))
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    context.load_default_certs()
    with closing(http.client.HTTPSConnection("ai.alive.org.tw", timeout=10, context=context)) as conn:
        path = "/hhc/worker/v1/" + ("report" if report is not None else "claim")
        body = report if report is not None else ({"print": profile} if profile else {})
        conn.request("POST", path, json.dumps(body), {
            "Content-Type": "application/json", "Authorization": "Bearer " + token})
        response = conn.getresponse()
        if response.status == 204:
            return None
        if report and "print" in report:
            require(response.status == 200 and response.headers.get("X-Job") == report["jobId"])
            require(response.headers.get_content_type() == "application/pdf" and
                    not response.headers.get("Content-Encoding") and not response.headers.get("Transfer-Encoding"))
            size = int(response.headers["Content-Length"])
            require(5 <= size <= 8 << 20)
            data = response.read(size + 1)
            require(len(data) == size and data.startswith(b"%PDF-"))
            return data
        require(report is None and response.status == 200)
        require(response.headers.get_content_type() == "application/json")
        raw = response.read(1025)
        require(len(raw) <= 1024)
        job = json.loads(raw.decode("utf-8"), object_pairs_hook=unique)
        validate(job, profile)
        return job


def journal(root):
    # An exclusive local SQLite connection serializes scheduled invocations,
    # including when the process commits before starting the media tool.
    path = local(root) / "receipts.sqlite"
    if os.path.lexists(path):
        require(local(path).is_file() and path.stat().st_nlink == 1)
    db = sqlite3.connect(path, timeout=0, isolation_level=None)
    try:
        db.execute("PRAGMA locking_mode=EXCLUSIVE")
        db.execute("PRAGMA synchronous=FULL")
        db.execute("""CREATE TABLE IF NOT EXISTS receipt(
            id TEXT PRIMARY KEY, source TEXT NOT NULL, state TEXT NOT NULL,
            count INTEGER NOT NULL DEFAULT 0, sent INTEGER NOT NULL DEFAULT 0)""")
        db.execute("UPDATE receipt SET state='unknown' WHERE state='running'")
        return db
    except Exception:
        db.close()
        raise


def poll(root, call, execute, profile=None):
    with closing(journal(root)) as db:
        def send(job_id, state, count):
            require(JOB.fullmatch(job_id) and type(count) is int)
            require(1 <= count <= 200 if state == "completed" else
                    state in ("failed", "unknown") and count == 0)
            call({"jobId": job_id, "state": state, "count": count})
            db.execute("UPDATE receipt SET sent=1 WHERE id=?", (job_id,))

        # A lost ACK must only repeat an identical final report, never the tool.
        for row in db.execute("SELECT id,state,count FROM receipt WHERE sent=0").fetchall():
            send(*row)
        job = call()
        if job is None:
            return
        validate(job, profile)
        job_id, source = job["jobId"], job.get("guard", job["sourceId"])
        previous = db.execute("SELECT source,state,count FROM receipt WHERE id=?", (job_id,)).fetchone()
        if previous:
            require(previous[0] == source)
            send(job_id, *previous[1:])
            return
        db.execute("INSERT INTO receipt(id,source,state) VALUES (?,?,'running')", (job_id, source))
        started = last = time.monotonic()

        def pulse(force=False):
            nonlocal last
            now = time.monotonic()
            if now - started >= 4 * 3600 or now - last >= 120:
                raise RuntimeError("lease lost")
            if force or now - last >= 30:
                try:
                    call({"jobId": job_id, "state": "running", "count": 0})
                except Exception:
                    raise RuntimeError("unacknowledged heartbeat") from None
                last = now

        try:
            if job["tool"] == PRINT:
                if db.execute("SELECT 1 FROM receipt WHERE source=? AND id<>? AND state='unknown'",
                              (source, job_id)).fetchone():
                    raise Rejected()
                device = print_profile(job)
                try:
                    pdf = call({"jobId": job_id, "state": "running", "count": 0, "print": job["sourceId"]})
                    require(pdf and hashlib.sha256(pdf).hexdigest() == job["sha256"] and time.time() < job["expiresAt"])
                except Exception:
                    raise Rejected() from None  # No Windows operation has started.
                print_a3(job, device, pdf)
                count = 1
            else:
                pulse(True)
                count = execute(root, job, pulse)
            require(type(count) is int and 1 <= count <= 200)
            state = "completed"
        except Rejected:
            state, count = "failed", 0
        except Exception:
            # Connection failure, timeout or uncertain local outcome. Never
            # include an exception string, command or file path in a receipt.
            state, count = "unknown", 0
        db.execute("UPDATE receipt SET state=?,count=? WHERE id=?", (state, count, job_id))
        send(job_id, state, count)


class Rejected(Exception):
    """The tool definitely did not start, or definitely rejected the input."""


def local(path):
    """Use existing local paths only. Reject links, junctions and Windows alternate streams."""
    require(path.is_absolute() and ".." not in path.parts)
    if os.name == "nt":
        import ctypes
        require(re.fullmatch("[a-zA-Z]:", path.drive))
        require(ctypes.windll.kernel32.GetDriveTypeW(path.anchor) == 3)  # DRIVE_FIXED
        require(all(":" not in part and not part.endswith((" ", ".")) for part in path.parts[1:]))
    for item in [*reversed(path.parents), path]:
        info = item.lstat()
        require(not stat.S_ISLNK(info.st_mode))
        require(not getattr(info, "st_file_attributes", 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT)
    return path


def locked_file(path):
    """Keep the same approved file readable but deny writes and replacement on NTFS."""
    require(local(path).is_file())
    if os.name != "nt":  # Only used by portable synthetic tests.
        return path.open("rb")
    import ctypes
    import msvcrt
    from ctypes import wintypes
    create = ctypes.windll.kernel32.CreateFileW
    create.argtypes = [wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p,
                       wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE]
    create.restype = wintypes.HANDLE
    handle = create(str(path), 0x80000000, 1, None, 3, 0, None)  # READ, SHARE_READ, OPEN_EXISTING
    if handle == wintypes.HANDLE(-1).value:
        raise OSError("local input unavailable")
    try:
        fd = msvcrt.open_osfhandle(handle, os.O_RDONLY | os.O_BINARY)
    except Exception:
        ctypes.windll.kernel32.CloseHandle(wintypes.HANDLE(handle))
        raise
    return os.fdopen(fd, "rb")


def digest(file, pulse):
    checksum = hashlib.sha256()
    for block in iter(lambda: file.read(4 << 20), b""):
        checksum.update(block)
        pulse()
    return checksum.hexdigest()


def invoke(script, tools, command, manifest, destination, pulse):
    require(command in ("export", "validate"))
    env = {name: os.environ[name] for name in ("SystemRoot", "WINDIR") if name in os.environ}
    env.update(PATH=str(tools), TEMP=str(destination.parent), TMP=str(destination.parent),
               NoDefaultCurrentDirectoryInExePath="1")
    args = [sys.executable, "-I", "-B", "-S", "-X", "utf8", str(script), command,
            "--manifest", str(manifest), "--output", str(destination)]
    with subprocess.Popen(args, cwd=destination.parent, env=env, stdin=subprocess.DEVNULL,
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as process:
        try:
            while True:
                try:
                    status = process.wait(timeout=2)
                    break
                except subprocess.TimeoutExpired:
                    pulse()
        except BaseException:
            if _job_handle is not None:
                # Stop the entire job immediately, without waiting for another
                # network call. The committed running receipt becomes unknown
                # on next startup, before any new work can be claimed.
                os._exit(70)
            if process.poll() is None:
                process.kill()  # Uncontained portable test process only.
            raise
    if status != 0:
        raise Rejected()


def load_manifest(path):
    with locked_file(path) as file:
        raw = file.read(262145)
    require(len(raw) <= 262144)
    doc = json.loads(raw.decode("utf-8-sig"), object_pairs_hook=unique)
    require(isinstance(doc, dict))
    doc.setdefault("tail_seconds", 1)
    require(set(doc) == {"date", "source", "tail_seconds", "tracks"})
    require(re.fullmatch("[0-9]{8}", doc["date"]))
    datetime.strptime(doc["date"], "%Y%m%d")
    require(type(doc["tail_seconds"]) in (int, float) and 0 <= doc["tail_seconds"] <= 60)
    require(isinstance(doc["tracks"], list) and 1 <= len(doc["tracks"]) <= 200)
    previous = 0
    for index, track in enumerate(doc["tracks"], 1):
        require(isinstance(track, dict) and set(track) == {"order", "speaker", "transcriber", "segments"})
        require(type(track["order"]) is int and track["order"] == index)
        for name in (track["speaker"], track["transcriber"]):
            require(isinstance(name, str) and 1 <= len(name) <= 64 and name == name.strip())
            require(not re.search(r'[<>:"/\\|?*\x00-\x1f]|\.\.|\.$', name))
        require(isinstance(track["segments"], list) and track["segments"])
        for segment in track["segments"]:
            require(isinstance(segment, dict) and set(segment) == {"start", "end"})
            start, end = segment["start"], segment["end"]
            require(type(start) in (int, float) and type(end) in (int, float))
            require(previous <= start < end < float("inf"))
            previous = end
    media = Path(doc["source"])
    if not media.is_absolute():
        require(len(media.parts) == 1)
        media = path.parent / media
    require(media.suffix.lower() in (".mp4", ".mkv", ".mov", ".wav", ".m4a", ".mp3", ".mka"))
    doc["source"] = str(local(media))
    return doc


def encode(doc):
    return json.dumps(doc, sort_keys=True, separators=(",", ":"), allow_nan=False).encode("ascii")


def bundle(manifest, hold, pulse):
    """Bind approvals to a specific recording, script, tools and segmentation."""
    doc = load_manifest(manifest)
    script = Path(os.environ["HHC_WORKER_SCRIPT"])
    require(script.name == "media_pipeline.py")
    tools = local(Path(os.environ["HHC_WORKER_BIN"]))
    checks = {}
    for key, path in (("pipeline", script), ("ffmpeg", tools / "ffmpeg.exe"),
                      ("ffprobe", tools / "ffprobe.exe"), ("source", Path(doc["source"]))):
        checks[key] = digest(hold.enter_context(locked_file(path)), pulse)
        if key == "pipeline":
            require(checks[key] == PIPELINE)
    source = hashlib.sha256(encode({"version": 1, "manifest": doc, "sha256": checks})).hexdigest()
    return source, doc, script, tools


def prepare(root, manifest):
    with ExitStack() as hold:
        source, doc, _, _ = bundle(manifest, hold, lambda: None)
        path = root / (source + ".json")
        if os.path.lexists(path):
            require(local(path).read_bytes() == encode(doc))
        else:
            with path.open("xb") as file:
                file.write(encode(doc))
        return source


def split(root, job, pulse):
    with ExitStack() as hold:
        try:
            source, doc, script, tools = bundle(root / (job["sourceId"] + ".json"), hold, pulse)
            require(source == job["sourceId"])
            work = root / job["jobId"]
            work.mkdir(mode=0o700)
            out = work / "out"
            manifest = work / "manifest.json"
            with manifest.open("xb") as file:
                file.write(encode(doc))
            hold.enter_context(locked_file(manifest))
        except (ValueError, OSError, TypeError, KeyError, OverflowError, RecursionError):
            raise Rejected() from None
        pulse(True)
        if time.time() >= job["expiresAt"]:
            raise Rejected()
        invoke(script, tools, "export", manifest, out, pulse)
        pulse()
        invoke(script, tools, "validate", manifest, out, pulse)
        pulse()
        files = list(local(out).iterdir())
        expected = {f"{t['order']:02d}-{t['speaker']}-{t['transcriber']}.mp3" for t in doc["tracks"]}
        if {p.name for p in files} != expected or any(
                not local(p).is_file()
                or p.stat().st_nlink != 1 or not p.stat().st_size for p in files):
            raise Rejected()
        return len(files)


def print_profile(job):
    # Only the locally reviewed profile may bind a queue and binary. No data
    # from the model or document becomes a command line, filename or URL.
    home = Path(__file__).resolve().parent
    try:
        with locked_file(home / "print-a3.json") as f:
            raw = f.read(4097)
        require(len(raw) <= 4096 and hashlib.sha256(raw).hexdigest() == job["profile"])
        device = json.loads(raw, object_pairs_hook=unique)
        require(set(device) - {"lpr"} == {"ip", "mac", "script", "driver", "acceptance", "validUntil", "queue", "host", "modes"})
        if "lpr" in device:
            lpr = device["lpr"]
            require(isinstance(lpr, dict) and set(lpr) == {"queue", "byteCount"})
            require(re.fullmatch(r"[A-Za-z0-9_.-]{1,100}", lpr["queue"]) and type(lpr["byteCount"]) is bool)
        require(device["host"] == os.environ["COMPUTERNAME"] and re.fullmatch(r"[A-Za-z0-9 -]{1,100}", device["queue"]))
        modes = device["modes"]
        require(isinstance(modes, list) and set(modes) <= {"a3:color", "a3:mono", "a3_short:color", "a3_short:mono"})
        require(job["mode"] + ":" + job["color"] in modes)
        ip = ipaddress.IPv4Address(device["ip"])
        require(ip.is_private and not ip.is_loopback and not ip.is_link_local and not ip.is_unspecified)
        require(re.fullmatch(r"(?:[0-9a-f]{2}-){5}[0-9a-f]{2}", device["mac"]))
        require(all(SOURCE.fullmatch(device[key]) for key in ("driver", "acceptance")))
        require(type(device["validUntil"]) is int and job["expiresAt"] <= device["validUntil"])
        return device
    except (KeyError, ValueError, TypeError, OSError):
        raise Rejected() from None


def print_a3(job, device, pdf):
    home = Path(__file__).resolve().parent
    script = home / "print_a3.ps1"
    try:
        command = Path(os.environ["SystemRoot"]) / "System32/WindowsPowerShell/v1.0/powershell.exe"
        with locked_file(script) as f:
            require(digest(f, lambda: None) == device["script"])
            require(time.time() < job["expiresAt"])
            payload = encode({"job": job, "device": device}) + b"\n" + pdf
            try:
                result = subprocess.run([str(command), "-NoProfile", "-NonInteractive", "-STA", "-File", str(script)],
                                        input=payload, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                        cwd=home, creationflags=subprocess.CREATE_NO_WINDOW, timeout=115)
            except Exception:
                raise RuntimeError("uncertain print delivery") from None
    except (KeyError, ValueError, TypeError, OSError):
        raise Rejected() from None
    if result.returncode == 20:
        raise Rejected()
    require(result.returncode == 0)


def main():
    require(os.name == "nt" and sys.version_info[:2] == (3, 13) and sys.flags.isolated)
    root = local(Path(os.environ["HHC_WORKER_ROOT"]))
    require(root.is_dir())
    token = os.environ.pop("HHC_WORKER_TOKEN", None)
    if len(sys.argv) == 3 and sys.argv[1] == "prepare":
        print(prepare(root, Path(sys.argv[2])))
    elif sys.argv[1:] == ["run"]:
        contain_process_tree()
        profile = os.environ.pop("HHC_WORKER_PRINT_PROFILE", None) or None
        if profile:
            profile = profile if SOURCE.fullmatch(profile) else None
        poll(root, lambda data=None: exchange(token, data, profile), split, profile)
    else:
        raise ValueError()


if __name__ == "__main__":
    try:
        main()
    except Exception:
        sys.exit("Worker stopped. Check local configuration, source approval and receipt state.")
