"""Read-only published church_weekly data exported from the original SQLite store.

The exporter runs on the source machine. The reader serves only its bounded,
published snapshot; neither requires the original Telegram database password,
member roster, draft content or old application session.
"""

import argparse
from contextlib import closing, contextmanager
import errno
import json
import logging
import math
import os
from pathlib import Path
import re
import sqlite3
import stat
import tempfile
import time
from urllib.parse import unquote, urlsplit


MAX_SNAPSHOT = 8 << 20
MAX_RECORD = 256 << 10
MAX_ISSUE = 999999999
DIGEST = re.compile(r"[0-9a-f]{64}")
ISSUE = re.compile(r"[1-9][0-9]{0,8}")
# This is the original Gateway church_weekly.query() current-revision join.
CURRENT_ISSUES = "SELECT i.* FROM issues i JOIN current_issues c ON i.issue=c.issue AND i.revision=c.revision ORDER BY i.issue DESC"


def require(condition):
    if not condition:
        raise ValueError("invalid published weekly snapshot")


def unique_object(items):
    result = {}
    for key, value in items:
        require(key not in result)
        result[key] = value
    return result


def reject_constant(_):
    raise ValueError("invalid published weekly snapshot")


def decode(raw):
    return json.loads(raw, object_pairs_hook=unique_object, parse_constant=reject_constant)


def encode(value):
    return json.dumps(value, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode("utf-8")


def text(value):
    return isinstance(value, str) and bool(value.strip()) and "\0" not in value


def positive(value):
    return type(value) is int and 1 <= value <= MAX_ISSUE


def source_label(source):
    # Citation retains the original PDF filename and SHA-256, never a source
    # machine path, signed URL, or network credential embedded in that path.
    require(text(source))
    if source.startswith(("https://", "http://")):
        source = unquote(urlsplit(source).path)
    label = source.replace("\\", "/").rsplit("/", 1)[-1]
    require(text(label) and len(label) <= 180 and label.lower().endswith(".pdf")
            and not any(ord(c) < 32 or c in "/\\:" for c in label))
    return label


def validate_record(record):
    require(type(record) is dict and set(record) == {
        "issue", "revision", "source", "source_sha256", "page_count", "payload", "published"
    })
    require(positive(record["issue"]) and positive(record["revision"]) and positive(record["page_count"]))
    require(source_label(record["source"]) == record["source"])
    require(isinstance(record["source_sha256"], str) and DIGEST.fullmatch(record["source_sha256"]))
    require(type(record["published"]) in (int, float) and math.isfinite(record["published"]) and record["published"] > 0)
    payload = record["payload"]
    require(type(payload) is dict and set(payload) == {"summary", "evidence", "announcements", "sayings"}
            and text(payload["summary"]) and isinstance(payload["evidence"], list) and payload["evidence"])
    # Preserve the original published payload fields and status; a candidate
    # is never silently upgraded to a verified quotation.
    for section in ("evidence", "announcements", "sayings"):
        require(isinstance(payload[section], list))
        for item in payload[section]:
            require(type(item) is dict and type(item.get("page")) is int
                    and 1 <= item["page"] <= record["page_count"] and text(item.get("quote")))
            if section == "sayings":
                require(item.get("status") in ("verified", "candidate"))
    require(len(encode(record)) <= MAX_RECORD)
    return record


def validate_snapshot(snapshot):
    require(type(snapshot) is dict and set(snapshot) == {"version", "exported_at", "issues"}
            and type(snapshot["version"]) is int and snapshot["version"] == 1
            and type(snapshot["exported_at"]) is int and snapshot["exported_at"] > 0
            and isinstance(snapshot["issues"], list))
    prior = MAX_ISSUE + 1
    for record in snapshot["issues"]:
        validate_record(record)
        require(record["issue"] < prior)
        prior = record["issue"]
    return snapshot


def export_snapshot(database, output):
    database = database.resolve(strict=True)
    require(not output.is_symlink())
    output = output.resolve()
    require(output not in (database, Path(str(database) + "-wal"), Path(str(database) + "-shm")))
    if output.exists():
        require(not output.samefile(database))
    # Always acquire this local, per-source lock before the fresh SQLite read.
    # An older publisher finishing later cannot overwrite a newer snapshot with
    # an older view; all exporters read current_issues inside the same lock.
    with export_lock(database):
        return _export_current(database, output)


@contextmanager
def export_lock(database, timeout=10):
    # The one original Windows publishing host owns the database directory.
    # Keep the empty lock file there, never on the NAS and never in the model.
    lock_path = database.with_name(database.name + ".published-export.lock")
    require(not lock_path.is_symlink())
    fd = os.open(lock_path, os.O_CREAT | os.O_RDWR | getattr(os, "O_NOFOLLOW", 0), 0o600)
    with os.fdopen(fd, "r+b", buffering=0) as lock:
        info = os.fstat(lock.fileno())
        require(stat.S_ISREG(info.st_mode) and not (getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0)))
        if os.name == "nt":
            import msvcrt
            # A Windows byte-range lock may extend past the empty lock file.
            # No sentinel write or delete is needed to claim the same byte.
            def acquire():
                lock.seek(0)
                msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
            def release():
                lock.seek(0)
                msvcrt.locking(lock.fileno(), msvcrt.LK_UNLCK, 1)
        else:
            import fcntl
            def acquire():
                fcntl.flock(lock.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            def release():
                fcntl.flock(lock.fileno(), fcntl.LOCK_UN)
        deadline = time.monotonic() + timeout
        while True:
            try:
                acquire()
                break
            except OSError as error:
                if error.errno not in (errno.EACCES, errno.EAGAIN, getattr(errno, "EDEADLK", errno.EACCES)):
                    raise
                if time.monotonic() >= deadline:
                    raise TimeoutError("published weekly export already running") from None
                time.sleep(0.1)
        try:
            yield
        finally:
            release()


def _export_current(database, output):
    # Read a coherent current-revision projection, including live committed
    # WAL records. Never copy or mutate the original SQLite database.
    uri = database.as_uri() + "?mode=ro"
    with closing(sqlite3.connect(uri, uri=True)) as db:
        db.execute("PRAGMA query_only=ON")
        db.execute("BEGIN")
        db.row_factory = sqlite3.Row
        rows = []
        size = 0
        for row in db.execute(CURRENT_ISSUES):
            record = {name: row[name] for name in (
                "issue", "revision", "source", "source_sha256", "page_count", "payload", "published"
            )}
            record["source"] = source_label(record["source"])
            record["payload"] = decode(record["payload"])
            validate_record(record)
            size += len(encode(record)) + 1
            require(size < MAX_SNAPSHOT)
            rows.append(record)
        # Do not claim success if a current pointer lacks its published row.
        require(db.execute("SELECT count(*) FROM current_issues").fetchone()[0] == len(rows))
    snapshot = validate_snapshot({"version": 1, "exported_at": int(time.time()), "issues": rows})
    wire = encode(snapshot)
    require(len(wire) <= MAX_SNAPSHOT)
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(dir=output.parent, delete=False) as file:
            temporary = Path(file.name)
            file.write(wire)
            file.flush()
            os.fsync(file.fileno())
        os.replace(temporary, output)
    finally:
        if temporary is not None:
            temporary.unlink(missing_ok=True)
    return len(rows)


def after_publish_commit(connection):
    """Optional Gateway hook; a delivery failure never undoes publication."""
    flag = os.environ.get("HHC_WEEKLY_EXPORT_ENABLED", "")
    if flag in ("", "false"):
        return None
    logger = logging.getLogger("hhc.weekly_snapshot")
    try:
        output = Path(os.environ.get("HHC_WEEKLY_EXPORT_PATH", ""))
        require(flag == "true" and output.is_absolute() and output.name == "published.json")
        require(not connection.in_transaction)
        source = [row[2] for row in connection.execute("PRAGMA database_list") if row[1] == "main"]
        require(len(source) == 1 and text(source[0]))
        database = Path(source[0])
        # Retry only a transient local/SMB or SQLite failure. Every attempt
        # takes the same lock and reads committed current_issues from scratch.
        for attempt in range(2):
            try:
                count = export_snapshot(database, output)
                logger.info("Published weekly snapshot export completed (%d records)", count)
                return True
            except (OSError, sqlite3.OperationalError):
                if attempt == 1:
                    raise
                time.sleep(0.25)
    except Exception:
        # Do not log publisher/source paths, records, quotes, credentials or
        # exception strings. A subsequent publication or manual export retries.
        logger.warning("Published weekly snapshot export failed")
        return False


def query_snapshot(path, issue):
    # Offline export verification. Atomic replacement lets each check inspect
    # one complete file. The online worker receives bytes, never a local path.
    require(not path.is_symlink())
    fd = os.open(path, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0))
    with os.fdopen(fd, "rb") as file:
        info = os.fstat(file.fileno())
        require(stat.S_ISREG(info.st_mode) and not (getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0)))
        raw = file.read(MAX_SNAPSHOT + 1)
    return query_published(raw, issue)


def query_published(raw, issue):
    require(isinstance(issue, str) and (issue == "latest" or ISSUE.fullmatch(issue)))
    require(0 < len(raw) <= MAX_SNAPSHOT)
    snapshot = validate_snapshot(decode(raw))
    record = next((item for item in snapshot["issues"] if issue == "latest" or item["issue"] == int(issue)), None)
    return {"version": 1, "snapshot_at": snapshot["exported_at"], "record": record}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Export only currently published church_weekly records from the existing source database.")
    parser.add_argument("--database", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    count = export_snapshot(args.database, args.output)
    print(f"Exported published record count: {count}")
