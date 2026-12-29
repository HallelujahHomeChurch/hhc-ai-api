"""Synthetic execution of the reviewed original Weekly.publish transaction."""

import hashlib
from contextlib import redirect_stdout
import io
import json
import os
from pathlib import Path
import sqlite3
import sys
import tempfile
import time
from types import ModuleType
import unittest
from unittest.mock import patch

import prepare_weekly_publisher as preparation

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "documents"))
import weekly_snapshot as exporter

# Exact CRLF fragment from the approved readonly Windows source trace.
ORIGINAL = ("""        encoded=json.dumps(payload,sort_keys=True,ensure_ascii=False)
        binding=json.dumps([actor,draft_id,encoded,expected_revision])
        self.db.execute('BEGIN IMMEDIATE')
        try:
            self.members.require_admin(actor)
            if request:
                prior=self.db.execute('SELECT * FROM weekly_requests WHERE id=?',(request,)).fetchone()
                if prior:
                    if prior['binding']!=binding:raise ValueError('Request reused for different correction')
                    self.db.commit();return json.loads(prior['result'])
                current=self.db.execute('SELECT revision FROM current_issues WHERE issue=?',(draft['issue'],)).fetchone()
                if not current or current['revision']!=expected_revision:raise ValueError('Correction base is stale')
            old=self.db.execute('SELECT * FROM issues WHERE issue=? AND source_sha256=? ORDER BY revision DESC LIMIT 1',(draft['issue'],draft['sha256'])).fetchone()
            if old:
                if old['payload']==encoded:self.db.commit();return self._decode(old)
                if expected_revision is None:raise ValueError('Existing source version has different content; explicit correction required')
            if expected_revision is None:
                current=self.db.execute('SELECT revision FROM current_issues WHERE issue=?',(draft['issue'],)).fetchone()
                if (current[0] if current else 0)!=draft['base_revision']:raise ValueError('Publication base changed; extract the current source again')
            revision=self.db.execute('SELECT COALESCE(MAX(revision),0)+1 FROM issues WHERE issue=?',(draft['issue'],)).fetchone()[0]
            self.db.execute('INSERT INTO issues VALUES(?,?,?,?,?,?,?)',(draft['issue'],revision,str(source),draft['sha256'],len(pages),encoded,time.time()))
            self.db.execute('INSERT OR REPLACE INTO current_issues VALUES(?,?)',(draft['issue'],revision))
            if request:
                result=self._decode(self.db.execute('SELECT * FROM issues WHERE issue=? AND revision=?',(draft['issue'],revision)).fetchone())
                self.db.execute('INSERT INTO weekly_requests VALUES(?,?,?)',(request,binding,json.dumps(result,ensure_ascii=False)))
            self.db.commit()
        except BaseException:self.db.rollback();raise
        return self.query(actor,draft['issue'])[0]
""").replace("\n", "\r\n").encode("utf-8")

def published(summary):
    return {"summary":summary,"evidence":[{"page":1,"quote":"Fixture evidence"}],
            "announcements":[],"sayings":[{"page":2,"quote":"Fixture verified","status":"verified"},
                                          {"page":3,"quote":"Fixture candidate","status":"candidate"}]}


class Members:
    def require_admin(self, actor):
        if actor != "fixture-admin":
            raise PermissionError()


class Publisher(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.database = Path(self.temp.name) / "weekly.sqlite"
        self.snapshot = Path(self.temp.name) / "published.json"
        self.db = sqlite3.connect(self.database)
        self.addCleanup(self.db.close)
        self.db.row_factory = sqlite3.Row
        self.db.executescript("""
            CREATE TABLE issues(issue INTEGER,revision INTEGER,source TEXT,source_sha256 TEXT,page_count INTEGER,payload TEXT,published REAL,PRIMARY KEY(issue,revision));
            CREATE TABLE current_issues(issue INTEGER PRIMARY KEY,revision INTEGER NOT NULL);
            CREATE TABLE weekly_requests(id TEXT PRIMARY KEY,binding TEXT NOT NULL,result TEXT NOT NULL);
        """)
        prefix = "class Weekly:\r\n    def publish(self, actor, draft_id, draft, source, pages, payload, expected_revision=None, request=None):\r\n"
        source = prefix.encode() + ORIGINAL
        # Real deployment does not override the full source SHA. The synthetic
        # shell contains only the exactly reviewed original transaction.
        with patch.object(preparation,"PUBLISHER_SHA256",hashlib.sha256(source).hexdigest()):
            candidate=preparation.patch_publisher(source)
        self.assertEqual(source[len(prefix):],ORIGINAL)
        self.assertTrue(candidate.startswith(prefix.encode()))
        package=ModuleType("fixture_workflows")
        package.__path__=[]
        modules=patch.dict(sys.modules,{"fixture_workflows":package,"fixture_workflows.weekly_snapshot":exporter})
        modules.start()
        self.addCleanup(modules.stop)
        globals_dict={"__name__":"fixture_workflows.church_weekly","__package__":"fixture_workflows",
                      "json":json,"time":time}
        exec(compile(candidate,"church_weekly.py","exec"),globals_dict)
        self.publisher=globals_dict["Weekly"]()
        self.publisher.db=self.db
        self.publisher.members=Members()
        self.publisher._decode=lambda row: {**dict(row),"payload":json.loads(row["payload"])}
        self.publisher.query=lambda actor,issue: [self.publisher._decode(row) for row in self.db.execute(
            "SELECT i.* FROM issues i JOIN current_issues c ON i.issue=c.issue AND i.revision=c.revision WHERE i.issue=?", (issue,))]
        self.draft={"issue":1753,"sha256":"a"*64,"base_revision":0}
        self.env=patch.dict(os.environ,{"HHC_WEEKLY_EXPORT_ENABLED":"true","HHC_WEEKLY_EXPORT_PATH":str(self.snapshot)})
        self.env.start()
        self.addCleanup(self.env.stop)

    def publish(self, summary, expected_revision=None, request=None, actor="fixture-admin"):
        return self.publisher.publish(actor,"fixture-draft",self.draft,Path("Synthetic.pdf"),["a","b","c"],
                                      published(summary),expected_revision,request)

    def current(self):
        return self.db.execute("SELECT revision FROM current_issues WHERE issue=1753").fetchone()[0]

    def latest(self):
        return exporter.query_snapshot(self.snapshot,"latest")["record"]

    def test_exact_fragment_and_default_off(self):
        self.assertEqual(len(ORIGINAL),2405)
        self.assertEqual(hashlib.sha256(ORIGINAL).hexdigest(),preparation.FRAGMENT_SHA256)
        with self.assertRaises(ValueError):
            preparation.patch_fragment(ORIGINAL.replace(b"BEGIN IMMEDIATE",b"BEGIN"))
        with self.assertRaises(ValueError):
            preparation.patch_publisher(ORIGINAL)
        os.environ["HHC_WEEKLY_EXPORT_ENABLED"]="false"
        self.assertEqual(self.publish("Original published")["revision"],1)
        self.assertEqual(self.current(),1)
        self.assertFalse(self.snapshot.exists())
        self.assertFalse(self.database.with_name(self.database.name+".published-export.lock").exists())

    def test_candidate_preview_and_staging_never_overwrite_source(self):
        prefix = "class Weekly:\r\n    def publish(self, actor, draft_id, draft, source, pages, payload, expected_revision=None, request=None):\r\n"
        raw = prefix.encode() + ORIGINAL
        source = Path(self.temp.name) / "church_weekly.py"
        candidate = Path(self.temp.name) / "staged.py"
        source.write_bytes(raw)
        argv = ["prepare_weekly_publisher.py","--source",str(source)]
        with patch.object(preparation,"PUBLISHER_SHA256",hashlib.sha256(raw).hexdigest()), \
             patch.object(sys,"argv",argv),redirect_stdout(io.StringIO()) as output:
            preparation.main()
            self.assertIn("Preview only",output.getvalue())
            self.assertNotIn(str(source),output.getvalue())
            self.assertFalse(candidate.exists())
            argv.extend(["--output",str(candidate)])
            preparation.main()
            self.assertEqual(candidate.read_bytes(),preparation.patch_publisher(raw))
            with self.assertRaises(FileExistsError):
                preparation.main()
        self.assertEqual(source.read_bytes(),raw)

    def test_publish_correction_and_idempotent_replay(self):
        self.assertEqual(self.publish("Initial")["revision"],1)
        self.assertEqual(self.latest()["revision"],1)
        self.snapshot.unlink()
        self.assertEqual(self.publish("Initial")["revision"],1)
        self.assertEqual(self.latest()["revision"],1)
        self.assertEqual(self.publish("Correction",1,"request-two")["revision"],2)
        self.assertEqual(self.publish("New correction",2,"request-three")["revision"],3)
        self.assertEqual(self.latest()["revision"],3)
        self.snapshot.unlink()
        # The old idempotency receipt is returned exactly; data export always
        # refreshes the current revision rather than the historical response.
        self.assertEqual(self.publish("Correction",1,"request-two")["revision"],2)
        self.assertEqual(self.latest()["revision"],3)
        self.assertEqual(self.latest()["payload"],published("New correction"))
        self.assertEqual(self.db.execute("SELECT count(*) FROM issues").fetchone()[0],3)
        before=self.snapshot.read_bytes()
        for args in [("Stale",1,"request-stale","fixture-admin"),("Wrong",None,None,"fixture-user")]:
            with self.assertRaises((ValueError,PermissionError)):
                self.publish(*args)
        self.assertEqual(self.snapshot.read_bytes(),before)
        self.assertEqual(self.current(),3)

    def test_delivery_failure_does_not_change_publication(self):
        self.publish("First")
        before=self.snapshot.read_bytes()
        with patch.object(exporter.os,"replace",side_effect=OSError("private fixture path")) as replace, \
             patch.object(exporter.time,"sleep"),self.assertLogs("hhc.weekly_snapshot",level="WARNING") as logs:
            result=self.publish("Corrected",1,"request-two")
        self.assertEqual(result["revision"],2)
        self.assertEqual(self.current(),2)
        self.assertEqual(replace.call_count,2)
        self.assertEqual(self.snapshot.read_bytes(),before)
        self.assertNotIn("private fixture path"," ".join(logs.output))
        self.assertEqual(self.publish("Corrected",1,"request-two")["revision"],2)
        self.assertEqual(self.latest()["revision"],2)

    def test_retry_refreshes_latest_committed_data(self):
        self.publish("First")
        replace=exporter.os.replace
        attempts=[]
        def fail_first(src,dst):
            attempts.append(1)
            if len(attempts)==1:
                with sqlite3.connect(self.database) as other:
                    other.execute("INSERT INTO issues VALUES(?,?,?,?,?,?,?)",
                                  (1753,2,"Synthetic.pdf","a"*64,3,json.dumps(published("Later")),time.time()))
                    other.execute("UPDATE current_issues SET revision=2 WHERE issue=1753")
                raise OSError("synthetic replacement failure")
            replace(src,dst)
        with patch.object(exporter.os,"replace",side_effect=fail_first),patch.object(exporter.time,"sleep"):
            self.assertTrue(exporter.after_publish_commit(self.db))
        self.assertEqual(len(attempts),2)
        self.assertEqual(self.latest()["revision"],2)
        self.assertEqual(self.latest()["payload"],published("Later"))

    def test_no_export_from_open_transaction(self):
        self.db.execute("BEGIN IMMEDIATE")
        with self.assertLogs("hhc.weekly_snapshot",level="WARNING"):
            self.assertFalse(exporter.after_publish_commit(self.db))
        self.assertTrue(self.db.in_transaction)
        self.assertFalse(self.snapshot.exists())
        self.db.rollback()

    def test_missing_hook_module_cannot_break_original_publish(self):
        with patch.dict(sys.modules,{"fixture_workflows.weekly_snapshot":None}), \
             self.assertLogs("fixture_workflows.church_weekly",level="WARNING") as logs:
            result=self.publish("Successful despite unavailable exporter")
        self.assertEqual(result["revision"],1)
        self.assertEqual(self.current(),1)
        self.assertFalse(self.snapshot.exists())
        self.assertNotIn("Successful despite unavailable exporter"," ".join(logs.output))

    def test_existing_return_is_evaluated_before_snapshot_export(self):
        original=exporter.after_publish_commit
        def later_publication(connection):
            # Another publication can commit while the SMB export is delayed.
            # Preserve the original caller's result and export fresh data.
            with sqlite3.connect(self.database) as other:
                other.execute("INSERT INTO issues VALUES(?,?,?,?,?,?,?)",
                              (1753,2,"Synthetic.pdf","a"*64,3,json.dumps(published("Later")),time.time()))
                other.execute("UPDATE current_issues SET revision=2 WHERE issue=1753")
            return original(connection)
        with patch.object(exporter,"after_publish_commit",side_effect=later_publication):
            result=self.publish("First")
        self.assertEqual(result["revision"],1)
        self.assertEqual(self.current(),2)
        self.assertEqual(self.latest()["revision"],2)


if __name__=="__main__":
    unittest.main()
