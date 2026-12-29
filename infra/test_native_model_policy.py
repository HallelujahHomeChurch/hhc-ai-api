"""Run only in an isolated, newly migrated official WebUI PostgreSQL fixture."""
import hashlib
import json
from pathlib import Path

import psycopg

DB = "postgresql://webui_fixture@pg-fixture:5432/hhc_webui"
BASE = Path(__file__).resolve().parent
GUIDE = json.dumps(dict(globalRules="synthetic workspace policy", nasRules="private fixture"))
SOUL = (BASE.parent / "SOUL.md").read_text()
# Replace only the production guide digest and only inside the disposable test.
SQL = (BASE / "native_model_policy.sql").read_text().replace(
    "293533df5e302762e8ebb7e4c54782124402fcb3e407142205ae829a0239e5c0",
    hashlib.sha256(GUIDE.encode()).hexdigest(),
)
ALIASES = ["hhc-chat", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"]


def run(action="install", review="", guide=GUIDE, soul=SOUL):
    with psycopg.connect(DB) as db:
        if not review:
            db.execute("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
        db.execute(
            "SELECT set_config('hhc.guide',%s,true) IS NOT NULL,set_config('hhc.soul',%s,true) IS NOT NULL,"
            "set_config('hhc.action',%s,true),set_config('hhc.reviewed',%s,true)",
            (guide, soul, action, review),
        )
        db.execute(SQL)
        return db.execute("SELECT current_setting('hhc.receipt')::jsonb").fetchone()[0]


def reject(**kw):
    try:
        run(**kw)
    except psycopg.errors.RaiseException:
        return
    raise AssertionError("negative scenario did not stop")


def state():
    with psycopg.connect(DB) as db:
        return db.execute(
            "SELECT id,user_id,name,base_model_id,params::jsonb,meta::jsonb,version_id FROM model ORDER BY id"
        ).fetchall()


with psycopg.connect(DB) as db:
    assert db.execute('SELECT count(*) FROM "user"').fetchone()[0] == 0
    db.execute(
        """INSERT INTO "user"(id,email,role) VALUES ('svc','model-owner@staff.invalid','user'),
        ('policy','hhc-policy-owner@staff.invalid','user'),('other','unrelated@example.invalid','user')"""
    )
    for alias in ALIASES + ["unrelated"]:
        db.execute(
            """INSERT INTO model(id,user_id,name,is_active,version_id,params,meta,created_at,updated_at)
            VALUES(%s,%s,%s,true,gen_random_uuid()::text,'{"temperature":0.3}','{"hidden":false,"description":"original"}',1,1)""",
            (alias, "svc" if alias in ALIASES else "other", alias),
        )
    db.execute(
        """INSERT INTO model_history(id,model_id,user_id,snapshot,created_at)
        SELECT version_id,id,user_id,jsonb_build_object('name',name,'params',params::jsonb,
          'base_model_id',base_model_id,'meta',meta::jsonb-'hidden'),1 FROM model"""
    )
    db.execute(
        """INSERT INTO access_grant(id,resource_type,resource_id,principal_type,principal_id,permission,created_at)
        SELECT gen_random_uuid()::text,'model',id,'user','*','read',1 FROM model WHERE user_id='svc'"""
    )

before = state()
receipt = run()
assert receipt["would_change"] == 4 and receipt["changed"] == 0 and before == state()
reject(guide="unapproved")
reject(soul="unapproved")
reject(review="0"*64)
assert run(review=receipt["review_sha256"])["changed"] == 4
active = state()
assert active[-1] == before[-1]
for prior, row in zip(before[:4], active[:4]):
    assert row[:4] == prior[:4] and row[5] == prior[5] and row[6] != prior[6]
    assert row[4]["temperature"] == 0.3 and row[4]["function_calling"] == "native"
    assert row[4]["system"].startswith(SOUL) and row[4]["system"].endswith("synthetic workspace policy")
    assert "private fixture" not in row[4]["system"]
assert run(review=run()["review_sha256"])["changed"] == 0
assert active == state()
assert run("restore", run("restore")["review_sha256"])["changed"] == 4
assert state() == before
assert run("restore")["would_change"] == 0
with psycopg.connect(DB) as db:
    assert db.execute("SELECT count(*) FROM model_history").fetchone()[0] == 9
    db.execute("""INSERT INTO skill(id,user_id,name,is_active,version_id,content,created_at,updated_at)
        VALUES('hhc-shared-global-rules','policy','HHC · AGENTS.md',false,'v1','shared global',1,1),
              ('hhc-shared-soul-rules','policy','HHC · SOUL.md',false,'v1','shared voice',1,1)""")
published = run(guide="",soul="")
assert published["published_policies"] == 2
assert run(review=published["review_sha256"], guide="", soul="")["changed"] == 4
assert state()[0][4]["system"].startswith("shared voice") and state()[0][4]["system"].endswith("shared global")
assert run("restore", run("restore")["review_sha256"])["changed"] == 4
reject(review=receipt["review_sha256"])
with psycopg.connect(DB) as db:
    db.execute("UPDATE skill SET is_active=true")
reject()
with psycopg.connect(DB) as db:
    db.execute("UPDATE skill SET is_active=false")
    db.execute("UPDATE access_grant SET permission='write' WHERE resource_id='hhc-chat'")
reject()
with psycopg.connect(DB) as db:
    db.execute("UPDATE access_grant SET permission='read'")
    db.execute("UPDATE model SET user_id='other' WHERE id='hhc-chat'")
reject()
with psycopg.connect(DB) as db:
    db.execute("UPDATE model SET user_id='svc', params='{\"system\":\"other\"}' WHERE id='hhc-chat'")
    db.execute("""UPDATE model_history SET snapshot=jsonb_set(snapshot::jsonb,'{params}', '{"system":"other"}'::jsonb)
                  WHERE id=(SELECT version_id FROM model WHERE id='hhc-chat')""")
reject()
print("Official model policy preview, apply, replay, restore, isolation and conflicts passed")
