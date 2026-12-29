import hashlib
import json
from pathlib import Path
import sqlite3
import tempfile
import unittest

from weekly_snapshot import export_snapshot, query_snapshot


def published(text):
    return {"summary": text, "evidence": [{"page": 1, "quote": "source evidence"}],
            "announcements": [{"page": 3, "quote": "source announcement", "title": "Announcement"}],
            "sayings": [{"page": 2, "quote": "source verified", "status": "verified"},
                        {"page": 3, "quote": "source candidate", "status": "candidate"}]}


class WeeklySnapshot(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.database = Path(self.temp.name) / "original.sqlite"
        self.snapshot = Path(self.temp.name) / "published.json"
        self.db = sqlite3.connect(self.database)
        self.addCleanup(self.db.close)
        self.db.executescript("""
          PRAGMA journal_mode=WAL;
          CREATE TABLE weekly_drafts(id TEXT PRIMARY KEY,issue INTEGER,source TEXT,sha256 TEXT,pages TEXT,created REAL,base_revision INTEGER NOT NULL DEFAULT 0);
          CREATE TABLE issues(issue INTEGER,revision INTEGER,source TEXT,source_sha256 TEXT,page_count INTEGER,payload TEXT,published REAL,PRIMARY KEY(issue,revision));
          CREATE TABLE current_issues(issue INTEGER PRIMARY KEY,revision INTEGER NOT NULL);
          CREATE TABLE legacy_sayings(id INTEGER PRIMARY KEY CHECK(id=1),body TEXT,sha256 TEXT);
          INSERT INTO weekly_drafts VALUES ('private-draft',1753,'Private/root','', 'private draft payload',1,0);
          INSERT INTO legacy_sayings VALUES (1,'unreviewed legacy body','');
          INSERT INTO current_issues VALUES (1752,1),(1753,2);
        """)
        self.insert(1752, 1, "older published issue")
        self.insert(1753, 1, "superseded revision")
        self.insert(1753, 2, "latest published issue")
        self.insert(1754, 1, "revision not published by current pointer")
        self.db.commit()

    def insert(self, issue, revision, summary, payload=None):
        self.db.execute("INSERT INTO issues VALUES(?,?,?,?,?,?,?)", (
            issue, revision, f"C:\\PrivateFixture\\Weekly-{issue}.pdf", hashlib.sha256(b"fixture PDF").hexdigest(),
            3, json.dumps(payload or published(summary)), 1700000000.5
        ))

    def test_current_rows_only_and_source_is_unchanged(self):
        old_db = self.database.read_bytes()
        old_wal = Path(str(self.database) + "-wal").read_bytes()
        self.assertEqual(export_snapshot(self.database, self.snapshot), 2)
        raw = self.snapshot.read_text()
        for forbidden in ("PrivateFixture", "superseded revision", "private draft payload", "unreviewed legacy body",
                          "revision not published by current pointer"):
            self.assertNotIn(forbidden, raw)
        latest = query_snapshot(self.snapshot, "latest")
        self.assertGreater(latest["snapshot_at"], 0)
        self.assertEqual(latest["record"]["issue"], 1753)
        self.assertEqual(latest["record"]["revision"], 2)
        self.assertEqual(latest["record"]["source"], "Weekly-1753.pdf")
        self.assertEqual(latest["record"]["source_sha256"], hashlib.sha256(b"fixture PDF").hexdigest())
        self.assertEqual(latest["record"]["payload"], published("latest published issue"))
        self.assertEqual(query_snapshot(self.snapshot, "1752")["record"]["revision"], 1)
        self.assertIsNone(query_snapshot(self.snapshot, "1754")["record"])
        self.assertEqual(self.database.read_bytes(), old_db)
        self.assertEqual(Path(str(self.database) + "-wal").read_bytes(), old_wal)
        self.assertEqual(self.db.execute("SELECT count(*) FROM weekly_drafts").fetchone()[0], 1)

    def test_atomic_update_and_invalid_projection(self):
        export_snapshot(self.database, self.snapshot)
        old = self.snapshot.read_bytes()
        self.db.execute("UPDATE current_issues SET revision=11 WHERE issue=1753")
        self.db.commit()
        with self.assertRaises(ValueError):
            export_snapshot(self.database, self.snapshot)
        self.assertEqual(self.snapshot.read_bytes(), old)
        malformed = published("malformed")
        malformed["sayings"][0]["status"] = "unknown"
        self.insert(1753, 11, "malformed", malformed)
        self.db.commit()
        with self.assertRaises(ValueError):
            export_snapshot(self.database, self.snapshot)
        self.assertEqual(self.snapshot.read_bytes(), old)
        self.insert(1753, 12, "newly published revision")
        self.db.execute("UPDATE current_issues SET revision=12 WHERE issue=1753")
        self.db.commit()
        self.assertEqual(export_snapshot(self.database, self.snapshot), 2)
        self.assertEqual(query_snapshot(self.snapshot, "latest")["record"]["revision"], 12)
        with self.assertRaises(ValueError):
            export_snapshot(self.database, self.database)

    def test_path_and_data_rejection(self):
        export_snapshot(self.database, self.snapshot)
        for issue in ("", "../file", "0", "01753", "1 OR 1=1", 1753):
            with self.subTest(issue=issue), self.assertRaises(ValueError):
                query_snapshot(self.snapshot, issue)
        alias = self.snapshot.with_name("alias.json")
        alias.symlink_to(self.snapshot)
        with self.assertRaises(OSError):
            query_snapshot(alias, "latest")
        with self.assertRaises(ValueError):
            export_snapshot(self.database, alias)
        valid = json.loads(self.snapshot.read_bytes())
        invalid = json.loads(self.snapshot.read_bytes())
        invalid["issues"][0]["payload"]["evidence"][0]["page"] = 4
        self.snapshot.write_text(json.dumps(invalid))
        with self.assertRaises(ValueError):
            query_snapshot(self.snapshot, "latest")
        invalid = valid
        invalid["issues"].append(invalid["issues"][-1])
        self.snapshot.write_text(json.dumps(invalid))
        with self.assertRaises(ValueError):
            query_snapshot(self.snapshot, "latest")
        self.snapshot.write_text('{"version":1,"version":1,"exported_at":1700000000,"issues":[]}')
        with self.assertRaises(ValueError):
            query_snapshot(self.snapshot, "latest")


if __name__ == "__main__":
    unittest.main()
