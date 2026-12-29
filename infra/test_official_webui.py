"""Network-isolated official Open WebUI OIDC + SCIM acceptance with disposable PG and a fake IdP."""

import base64
import hashlib
import json
import os
import secrets
import subprocess
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlencode, urlparse

import jwt
import psycopg2
import requests
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

assert os.environ["DATABASE_URL"] == "postgresql://webui_fixture@pg-fixture:5432/webui_oidc"
assert os.getuid() == 10001
origin = "http://127.0.0.1:8080"
issuer = "http://127.0.0.1:9050"
callback = origin + "/oauth/oidc/login/callback"
client = "hhc-webui-native"
password = secrets.token_hex(24)
key = Ed25519PrivateKey.generate()
jwk = json.loads(jwt.algorithms.OKPAlgorithm.to_jwk(key.public_key()))
jwk.update(kid="fixture", alg="EdDSA", use="sig")


def uid():
    return str(uuid.uuid4())


subjects = [uid() for _ in range(3)]
ids = [uid(), uid()]
chats = [uid(), uid()]
files = [uid(), uid()]
codes = {}


class Provider(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def ok(self, data):
        encoded = json.dumps(data).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)

    def do_GET(self):
        if self.path == "/.well-known/openid-configuration":
            self.ok(
                {
                    "issuer": issuer,
                    "jwks_uri": issuer + "/jwks",
                    "authorization_endpoint": issuer + "/authorize",
                    "token_endpoint": issuer + "/token",
                    "response_types_supported": ["code"],
                    "subject_types_supported": ["public"],
                    "id_token_signing_alg_values_supported": ["EdDSA"],
                    "token_endpoint_auth_methods_supported": ["client_secret_basic"],
                    "code_challenge_methods_supported": ["S256"],
                }
            )
        elif self.path == "/jwks":
            self.ok({"keys": [jwk]})
        else:
            self.send_error(404)

    def do_POST(self):
        assert self.path == "/token"
        assert (
            self.headers["Authorization"]
            == "Basic " + base64.b64encode((client + ":" + password).encode()).decode()
        )
        form = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
        assert form["redirect_uri"] == [callback]
        i, state, role = codes.pop(form["code"][0])
        assert (
            base64.urlsafe_b64encode(hashlib.sha256(form["code_verifier"][0].encode()).digest())
            .decode()
            .rstrip("=")
            == state["code_challenge"][0]
        )
        t = int(time.time())
        claims = {
            "iss": issuer,
            "sub": subjects[i],
            "aud": client,
            "nonce": state["nonce"][0],
            "exp": t + 300,
            "iat": t,
            "name": "Person" + str(i),
            "email": f"actual{i}@example.org",
            "email_verified": True,
            "auth_version": 7,
            "hhc_webui_email": subjects[i] + "@staff.invalid",
        }
        if role:
            claims["roles"] = [role]
        self.ok(
            {
                "access_token": uid(),
                "refresh_token": uid(),
                "token_type": "Bearer",
                "expires_in": 300,
                "id_token": jwt.encode(claims, key, algorithm="EdDSA", headers={"kid": "fixture"}),
            }
        )


threading.Thread(target=ThreadingHTTPServer(("127.0.0.1", 9050), Provider).serve_forever, daemon=True).start()
env = dict(
    os.environ,
    OFFLINE_MODE="true",
    BYPASS_ADMIN_ACCESS_CONTROL="false",
    WEBUI_SECRET_KEY=secrets.token_hex(32),
    OAUTH_CLIENT_ID=client,
    OAUTH_CLIENT_SECRET=password,
    WEBUI_URL=origin,
    OPENID_PROVIDER_URL=issuer + "/.well-known/openid-configuration",
    OPENID_REDIRECT_URI=callback,
    OAUTH_TOKEN_ENDPOINT_AUTH_METHOD="client_secret_basic",
    OAUTH_CODE_CHALLENGE_METHOD="S256",
    OAUTH_SCOPES="openid profile email offline_access",
    ENABLE_OAUTH_SIGNUP="true",
    OAUTH_EMAIL_CLAIM="hhc_webui_email",
    OAUTH_MERGE_ACCOUNTS_BY_EMAIL="false",
    OAUTH_UPDATE_EMAIL_ON_LOGIN="false",
    OAUTH_UPDATE_NAME_ON_LOGIN="true",
    ENABLE_OAUTH_ROLE_MANAGEMENT="true",
    OAUTH_ALLOWED_ROLES="admin,user",
    OAUTH_ADMIN_ROLES="",
    ENABLE_PASSWORD_AUTH="false",
    ENABLE_LOGIN_FORM="false",
    ENABLE_SIGNUP="false",
    ENABLE_PERSISTENT_CONFIG="false",
    ENABLE_OAUTH_PERSISTENT_CONFIG="false",
    ENABLE_OPENAI_API="false",
    ENABLE_OLLAMA_API="false",
    VECTOR_DB="pgvector",
    EMBEDDING_ENGINE="openai",
    EMBEDDING_MODEL="text-embedding-3-small",
    EMBEDDING_OPENAI_API_BASE_URL="http://127.0.0.1:8082",
    EMBEDDING_OPENAI_API_KEY="local-only",
    HF_HUB_OFFLINE="1",
    ENABLE_ADMIN_CHAT_ACCESS="false",
    ENABLE_WEBSOCKET_SUPPORT="false",
    ENABLE_SCIM="true",
    SCIM_AUTH_PROVIDER="oidc",
    SCIM_TOKEN=secrets.token_hex(32),
    ENABLE_AUTOMATIONS="true",
    USER_PERMISSIONS_FEATURES_AUTOMATIONS="true",
    SCHEDULER_POLL_INTERVAL="2",
    USER_PERMISSIONS_WORKSPACE_SKILLS_ACCESS="true",
    USER_PERMISSIONS_WORKSPACE_SKILLS_ALLOW_SHARING="true",
    USER_PERMISSIONS_WORKSPACE_SKILLS_ALLOW_PUBLIC_SHARING="true",
    USER_PERMISSIONS_FEATURES_MEMORIES="true",
    ENABLE_MEMORIES="true",
    ENABLE_OAUTH_ID_TOKEN_COOKIE="false",
    GLOBAL_LOG_LEVEL="WARNING",
)
# Keep server logs private. Only synthetic assertion labels leave the fixture.
proc = subprocess.Popen(
    [
        "python",
        "-m",
        "uvicorn",
        "open_webui.main:app",
        "--host",
        "127.0.0.1",
        "--port",
        "8080",
        "--no-access-log",
    ],
    env=env,
    stdout=subprocess.DEVNULL,
    stderr=subprocess.DEVNULL,
)
for i in range(210):
    if proc.poll() is not None:
        raise RuntimeError("startup")
    try:
        if requests.get(origin + "/health", timeout=1).ok:
            break
    except requests.RequestException:
        time.sleep(1)
        continue
    time.sleep(1)
else:
    raise RuntimeError("timeout")
assert not os.access("/app/backend/open_webui", os.W_OK)
assert not os.access("/app/build", os.W_OK)
assert os.access(os.environ["STATIC_DIR"], os.W_OK)
for asset in ("favicon.png", "loader.js"):
    actual = requests.get(origin + "/static/" + asset, timeout=5)
    assert actual.ok and actual.content == (Path("/app/build/static") / asset).read_bytes()
print("Non-root startup and official static files verified", flush=True)

# Simulate two existing trusted-header users with different OAuth history.
db = psycopg2.connect(os.environ["DATABASE_URL"])
c = db.cursor()
n = int(time.time())
for i, id in enumerate(ids):
    email = subjects[i] + "@staff.invalid"
    c.execute(
        "insert into \"user\"(id,name,email,role,profile_image_url,created_at,updated_at,last_active_at,settings) values(%s,%s,%s,'user','/user.png',%s,%s,%s,%s)",
        (id, "Someone", email, n, n, n, json.dumps({"ui": {"seed": i}})),
    )
    c.execute(
        "insert into auth(id,email,password,session_stamp) values(%s,%s,%s,%s)", (id, email, uid(), uid())
    )
    c.execute(
        "insert into chat(id,user_id,title,chat,created_at,updated_at,archived) values(%s,%s,'probe','{}',%s,%s,false)",
        (chats[i], id, n, n),
    )
    c.execute(
        "insert into chat_view_state(user_id,chat_id,state,updated_at) values(%s,%s,'{}',%s)",
        (id, chats[i], n),
    )
    c.execute(
        "insert into file(id,user_id,filename,path,data,meta,created_at,updated_at) values(%s,%s,'example.txt','synthetic','{}','{}',%s,%s)",
        (files[i], id, n, n),
    )
    c.execute(
        "insert into memory(id,user_id,content,created_at,updated_at) values(%s,%s,'test',%s,%s)",
        (uid(), id, n, n),
    )
    c.execute(
        "insert into skill(id,user_id,name,content,description,meta,created_at,updated_at,is_active) values(%s,%s,%s,'test','test','{}',%s,%s,true)",
        ("probe" + str(i), id, "probe" + str(i), n, n),
    )
    c.execute(
        "insert into document_chunk(id,collection_name,vector,text,vmetadata) values(%s,%s,%s,'test','{}')",
        (uid(), "user-memory-" + id, json.dumps([1.0] * 1536)),
    )
c.execute(
    """update "user" set oauth=case when id=%s then 'null'::json else '{"other":{"sub":"preserve"}}'::json end""",
    (ids[0],),
)
db.commit()


def snapshot():
    return [one(t) for t in ["chat", "file", "memory", "skill", "chat_view_state", "document_chunk"]]


def one(t):
    c.execute("select row_to_json(t)::text from " + t + " t order by 1")
    return c.fetchall()


old = snapshot()
db.commit()
prebind = Path('/fixture/native_oidc_prebind.sql').read_text()
# Use this isolated database name only in the fixture, never the production script.
assert prebind.count("current_database()<>'hhc_webui'") == 1
prebind = prebind.replace("current_database()<>'hhc_webui'", "current_database()<>'webui_oidc'")
try:
    c.execute(prebind)
except psycopg2.errors.RaiseException:
    db.rollback()
else:
    raise AssertionError("unreviewed linkage was allowed")
prebind = prebind.replace('expected_humans CONSTANT integer := -1', 'expected_humans CONSTANT integer := 2')
prebind = prebind.replace('expected_missing CONSTANT integer := -1', 'expected_missing CONSTANT integer := 2')
c.execute(prebind)
c.execute(prebind)  # The exact reviewed linkage is idempotent.
c.execute('''select count(*) from "user" where oauth->'oidc'->>'sub'=split_part(email,'@',1)''')
assert c.fetchone()[0] == 2
c.execute("""select count(*) from "user" where oauth->'other'->>'sub'='preserve'""")
assert c.fetchone()[0] == 1
db.commit()


def login(i, role, *, denied=False):
    s = requests.Session()
    r = s.get(origin + "/oauth/oidc/login", allow_redirects=False)
    assert r.status_code == 302
    q = parse_qs(urlparse(r.headers["Location"]).query)
    assert set(q["scope"][0].split()) == {"openid", "email", "profile", "offline_access"}
    assert (
        q["code_challenge_method"] == ["S256"]
        and q["client_id"] == [client]
        and q["redirect_uri"] == [callback]
        and q["nonce"]
    )
    code = uid()
    codes[code] = (i, q, role)
    r = s.get(callback + "?" + urlencode({"code": code, "state": q["state"][0]}), allow_redirects=False)
    assert r.status_code == 307
    a = s.get(origin + "/api/v1/auths/")

    if denied:
        assert a.status_code == 401
        return
    assert a.status_code == 200
    p = a.json()
    if i == 2:
        ids.append(p["id"])
    assert (
        p["id"] == ids[i] and p["email"] == subjects[i] + "@staff.invalid" and p["name"] == "Person" + str(i)
    )
    assert p["role"] == "user"

    return s


sessions = [login(0, "admin"), login(1, "user")]
for pth, keys in [("chats/", chats), ("files/", files), ("skills/id/", ["probe0", "probe1"])]:
    matrix = [[s.get(origin + "/api/v1/" + pth + k).status_code for k in keys] for s in sessions]
    print("access matrix", pth, matrix, flush=True)
    assert (
        matrix[0][0] == matrix[1][1] == 200
        and matrix[0][1] in (401, 403, 404)
        and matrix[1][0] in (401, 403, 404)
    )
# Sharing is a voluntary grant for the native human role. Existing skills are
# private unless their owner explicitly grants access.
owner, peer = sessions
skill_id = "fixture-native-shared-skill"
skill_url = origin + "/api/v1/skills/id/" + skill_id
skill_form = dict(id=skill_id, name="Fixture native shared skill", description="synthetic",
                  content="# Synthetic skill\nUse a fixture input.", access_grants=[])
same_origin = {"Origin": origin}
r = owner.post(origin+"/api/v1/skills/create", json=skill_form, headers=same_origin)
assert r.ok and r.json()["user_id"] == ids[0] and not r.json()["access_grants"]
assert peer.get(skill_url).status_code in (401, 403, 404)
assert requests.get(skill_url).status_code in (401, 403, 404)
read_grant = {"principal_type":"user", "principal_id":"*", "permission":"read"}
r = owner.post(skill_url+"/access/update", json={"access_grants":[read_grant]}, headers=same_origin)
assert r.ok and len(r.json()["access_grants"]) == 1
assert all(r.json()["access_grants"][0][k] == v for k, v in read_grant.items())
visible = peer.get(skill_url)
assert visible.ok and visible.json()["content"] == skill_form["content"] and visible.json()["write_access"] is False
assert owner.get(skill_url).json()["write_access"] is True
menu = peer.get(origin+"/api/v1/skills/list").json()["items"]
assert any(s["id"]==skill_id and s["write_access"] is False for s in menu)
assert peer.post(skill_url+"/update", json={**skill_form, "content":"attempted edit"}, headers=same_origin).status_code in (401, 403, 404)
assert peer.post(skill_url+"/access/update", json={"access_grants":[]}, headers=same_origin).status_code in (401, 403, 404)
assert peer.delete(skill_url+"/delete", headers=same_origin).status_code in (401, 403, 404)
assert requests.get(skill_url).status_code in (401,403,404)
assert requests.get(origin+"/api/v1/skills/list").status_code in (401,403,404)
# Anonymous sharing is outside the official Skill grant policy.
anyone = {"principal_type":"anyone","principal_id":"*","permission":"read"}
assert owner.post(skill_url+"/access/update", json={"access_grants":[anyone]}, headers=same_origin).status_code == 403
assert owner.get(skill_url).json()["content"] == skill_form["content"]
for i, s in enumerate(sessions):
    assert s.get(origin+"/api/v1/skills/id/probe"+str(i)).ok
    assert s.get(origin+"/api/v1/skills/id/probe"+str(1-i)).status_code in (401,403,404)
assert owner.post(skill_url+"/access/update", json={"access_grants":[]}, headers=same_origin).ok
assert peer.get(skill_url).status_code in (401,403,404)
assert owner.delete(skill_url+"/delete", headers=same_origin).ok
print("Voluntary user:* read Skill sharing, other signed-in user read-only, anonymous denied, private Skills unchanged", flush=True)
login(0, "user")
login(0, "denied", denied=True)
login(2, "user")
c.execute('select count(*) from "user"')
assert c.fetchone()[0] == 3 and old == snapshot()
c.execute("""select id,settings from "user" """)
assert all(s["ui"]["seed"] == ids.index(id) for id, s in c.fetchall() if id in ids[:2])
print(
    "2 prelinked accounts, 1 eligible JIT account, unchanged chat, file metadata, skill, memory, vector, view state and settings",
    flush=True,
)
for i, s in enumerate(sessions):
    r = s.get(origin + "/api/v1/memories/")
    print("memories", r.status_code, flush=True)
    assert r.ok and len(r.json()) == 1 and r.json()[0]["user_id"] == ids[i]


def active(i, value):
    headers = {"Authorization": "Bearer " + env["SCIM_TOKEN"]}
    email = subjects[i] + "@staff.invalid"
    users = requests.get(
        origin + "/api/v1/scim/v2/Users", headers=headers, params={"filter": 'userName eq "' + email + '"'}
    ).json()
    assert (
        users["totalResults"] == 1
        and users["Resources"][0]["id"] == ids[i]
        and users["Resources"][0]["userName"] == email
    )
    print("SCIM exact name and ID resolved", flush=True)
    r = requests.patch(
        origin + "/api/v1/scim/v2/Users/" + ids[i],
        headers={"Authorization": "Bearer " + env["SCIM_TOKEN"]},
        json={"Operations": [{"op": "replace", "path": "active", "value": value}]},
    )
    print("SCIM", value, r.status_code, flush=True)
    assert r.ok and r.json()["active"] == value


def validate(i, expected):
    s = sessions[i]
    codes = [
        s.get(origin + path).status_code
        for path in [
            "/api/v1/auths/",
            "/api/v1/chats/" + chats[i],
            "/api/v1/files/" + files[i],
            "/api/v1/memories/",
        ]
    ]
    print("access post-SCIM", i, codes, flush=True)
    assert all((code == 200) if expected else (code == 401) for code in codes)


old_cookies = sessions[1].cookies.copy()
active(1, False)
login(1, "user", denied=True)
validate(1, False)
validate(0, True)
c.execute("select count(*) from oauth_session where user_id=%s", (ids[1],))
assert c.fetchone()[0] == 0
# A due schedule for an archived owner must not be picked up. The scheduler
# must still claim an expired control owned by the other active user.
job = uid()
c.execute(
    "insert into automation (id,user_id,name,data,is_active,next_run_at,created_at,updated_at) values(%s,%s,'Synthetic',%s,true,%s,%s,%s)",
    (
        job,
        ids[1],
        json.dumps(
            {
                "action": {
                    "type": "prompt",
                    "model_id": "hhc-chat",
                    "prompt": "Synthetic",
                    "target": {"type": "chat", "new_chat": True},
                },
                "triggers": [{"type": "schedule", "rrule": "FREQ=DAILY;BYHOUR=12;BYMINUTE=20"}],
            }
        ),
        time.time_ns(),
        time.time_ns(),
        time.time_ns(),
    ),
)
control = uid()
c.execute(
    "insert into automation (id,user_id,name,data,is_active,next_run_at,created_at,updated_at,expires_at) select %s,%s,name,data,true,next_run_at,created_at,updated_at,1 from automation where id=%s",
    (control, ids[0], job),
)
db.commit()
for _ in range(24):
    c.execute("select is_active from automation where id=%s", (control,))
    if not c.fetchone()[0]:
        break
    time.sleep(1)
else:
    raise AssertionError("scheduler did not run")
c.execute("select last_run_at, next_run_at from automation where id=%s", (job,))
last, upcoming = c.fetchone()
assert not last and upcoming < time.time_ns()
c.execute("select count(*) from automation_run where automation_id=%s", (job,))
assert c.fetchone()[0] == 0
print("scheduler ran positive control, skipped archived owner untouched", flush=True)
c.execute("update automation set is_active=false where id=%s", (job,))
db.commit()
active(1, True)
sessions[1].cookies = old_cookies
validate(1, False)
sessions[1] = login(1, "user")
validate(1, True)
assert old == snapshot()
s = sessions[1]
r = s.post(
    origin + "/api/v1/auths/sessions/refresh/browser", headers={"Origin": origin}, json={"request_id": uid()}
)
assert r.status_code == 200
r = s.post(origin + "/api/v1/auths/signout", headers={"Origin": origin})
assert r.status_code == 200
validate(1, False)
c.execute("select count(*) from oauth_session where user_id=%s", (ids[1],))
assert c.fetchone()[0] == 1  # A logout retains the last provider session for automations.
proc.terminate()
proc.wait(timeout=20)
print("Official WebUI OIDC, owner isolation, refresh, logout, and SCIM checks passed")
