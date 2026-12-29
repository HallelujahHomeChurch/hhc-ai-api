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
import socketio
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
native_identity_key = secrets.token_hex(32)
embedding_key = "synthetic-embedding-fixture"
native_tokens = {}
native_refresh_tokens = {}
native_revoked = set()
provider_calls = []
embedding_calls = []
provider_denied = []
provider_lock = threading.Lock()
memory_markers = ["fixture-private-memory-owner", "fixture-private-memory-peer"]
productivity_actions = {}
productivity_results = {}
productivity_call_ids = {}
productivity_tools = {"search_notes", "manage_note", "search_canvases", "manage_canvas",
                      "search_artifacts", "manage_artifact", "write_todos", "search_tasks",
                      "manage_task", "list_calendars", "search_calendar_events", "manage_calendar_event"}


class Provider(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def ok(self, data, status=200):
        encoded = json.dumps(data).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)

    def stream_reply(self, model, delta, reason):
        ident = "chatcmpl-"+uid()
        def chunk(content, finish=None):
            return {"id":ident,"object":"chat.completion.chunk","created":int(time.time()),"model":model,
                    "choices":[{"index":0,"delta":content,"finish_reason":finish}]}
        chunks = [chunk({"role":"assistant", **delta}), chunk({},reason)]
        encoded = ("".join("data: "+json.dumps(event)+"\n\n" for event in chunks)+"data: [DONE]\n\n").encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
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
        elif self.path == "/ai/v1/models":
            self.ok({"object":"list","data":[{"id":alias,"object":"model","owned_by":"fixture"} for alias in ("hhc-chat","gpt-6.1-terra")]})
        else:
            self.send_error(404)

    def do_POST(self):
        if self.path.startswith("/ai/v1/"):
            self.native_inference()
            return
        assert self.path == "/token"
        assert (
            self.headers["Authorization"]
            == "Basic " + base64.b64encode((client + ":" + password).encode()).decode()
        )
        form = parse_qs(self.rfile.read(int(self.headers["Content-Length"])).decode())
        if form.get("grant_type") == ["refresh_token"]:
            subject = native_refresh_tokens.pop(form["refresh_token"][0], None)
            if subject is None or subject in native_revoked:
                return self.ok({"error":"invalid_grant"},400)
            access, refresh = uid(), uid()
            native_tokens[access] = subject
            native_refresh_tokens[refresh] = subject
            return self.ok({"access_token":access,"refresh_token":refresh,"token_type":"Bearer","expires_in":3600})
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
        access, refresh = uid(), uid()
        native_tokens[access] = subjects[i]
        native_refresh_tokens[refresh] = subjects[i]
        self.ok(
            {
                "access_token": access,
                "refresh_token": refresh,
                "token_type": "Bearer",
                "expires_in": 3600,
                "id_token": jwt.encode(claims, key, algorithm="EdDSA", headers={"kid": "fixture"}),
            }
        )

    def native_inference(self):
        data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        bearer = self.headers.get("Authorization", "").removeprefix("Bearer ")
        token = self.headers.get("X-OpenWebUI-User-JWT")
        identity = jwt.decode(token, native_identity_key, algorithms=["HS256"], issuer="open-webui") if token else {}
        email = identity.get("email", "")
        subject = email.removesuffix("@staff.invalid")
        assert not any(self.headers.get(k) for k in ("X-OpenWebUI-User-Email","X-OpenWebUI-User-Id"))
        if self.path == "/ai/v1/embeddings":
            assert bearer == embedding_key
            if subject and subject in native_revoked:
                return self.ok({"error":{"message":"denied"}},401)
            inputs = data["input"] if isinstance(data["input"],list) else [data["input"]]
            if subject:
                assert subject in subjects and identity["sub"] == ids[subjects.index(subject)]
            with provider_lock:
                embedding_calls.append((subject, json.dumps(inputs,ensure_ascii=False)))
            return self.ok({"object":"list","model":"text-embedding-3-small","data":[
                {"object":"embedding","index":i,"embedding":[0.01]*1536} for i in range(len(inputs))],
                "usage":{"prompt_tokens":len(inputs),"total_tokens":len(inputs)}})
        assert self.path == "/ai/v1/chat/completions"
        text = json.dumps(data["messages"],ensure_ascii=False)
        if "Review the completed conversation turn" in text:
            kind = "memory"
        elif "Generate a concise title summarizing the chat history" in text:
            kind = "title"
        elif "Generate 1-3 broad tags" in text:
            kind = "tags"
        elif "Predict 3-5 useful messages" in text:
            kind = "follow_up"
        else:
            kind = "chat"
        # The fixture enforces the same native request identity boundary.
        allowed = subject in subjects and native_tokens.get(bearer) == subject and identity.get("sub") == ids[subjects.index(subject)] and subject not in native_revoked
        if not allowed:
            with provider_lock:
                provider_denied.append((subject,kind))
            return self.ok({"error":{"message":"denied"}},401)
        # The actual Go native endpoint accepts these exact common keys. Test
        # the official outbound request shapes before accepting simulation.
        assert set(data) <= {"model","messages","stream","stream_options","max_tokens","max_completion_tokens","tools","tool_choice","parallel_tool_calls"}
        assert all(set(message) <= {"role","content","name","tool_call_id","tool_calls"} for message in data["messages"])
        assert data["model"] in ("hhc-chat","gpt-6.1-terra")
        with provider_lock:
            provider_calls.append((subject,kind,data["model"],text))
        last_user = next((m.get("content") for m in reversed(data["messages"]) if m["role"]=="user"), None)
        action = productivity_actions.get(last_user) if isinstance(last_user,str) else None
        if kind=="chat" and action:
            assert data["stream"] is True
            ident = productivity_call_ids.get((subject,last_user))
            tool_result = next((m["content"] for m in reversed(data["messages"])
                                if ident and m["role"]=="tool" and m.get("tool_call_id")==ident), None)
            if tool_result is not None:
                with provider_lock:
                    try:
                        productivity_results[(subject,last_user)] = json.JSONDecoder().raw_decode(tool_result)[0]
                    except json.JSONDecodeError:
                        productivity_results[(subject,last_user)] = {"error":tool_result}
                return self.stream_reply(data["model"], {"content":"Synthetic productivity reply"}, "stop")
            names={entry["function"]["name"] for entry in data["tools"]}
            assert productivity_tools <= names
            assert not names & {"search_channels","search_channel_messages","view_channel_message","notify"}
            name,args=action
            call={"index":0,"id":"call_"+uid(),"type":"function","function":{"name":name,"arguments":json.dumps(args)}}
            with provider_lock:
                productivity_call_ids[(subject,last_user)] = call["id"]
            return self.stream_reply(data["model"], {"tool_calls":[call]}, "tool_calls")
        if kind=="memory":
            i=subjects.index(subject)
            assert memory_markers[i] in text and memory_markers[1-i] not in text
            answer=json.dumps({"operations":[{"action":"add","type":"user","path":"fixture","content":"fixture-learned-"+str(i)}]})
        elif kind=="title":
            answer=json.dumps({"title":"Fixture title"})
        elif kind=="tags":
            answer=json.dumps({"tags":["FixtureTag"]})
        elif kind=="follow_up":
            answer=json.dumps({"follow_ups":["Fixture follow-up"]})
        else:
            answer="Synthetic reply"
            if "fixture-revoke-on-reply" in text:
                native_revoked.add(subject)
        self.ok({"id":"chatcmpl-"+uid(),"object":"chat.completion","created":int(time.time()),"model":data["model"],
                 "choices":[{"index":0,"message":{"role":"assistant","content":answer},"finish_reason":"stop"}],
                 "usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}})


threading.Thread(target=ThreadingHTTPServer(("127.0.0.1", 9050), Provider).serve_forever, daemon=True).start()
env = dict(
    os.environ,
    OFFLINE_MODE="true",
    CORS_ALLOW_ORIGIN=origin,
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
    ENABLE_OPENAI_API="true",
    OPENAI_API_BASE_URLS=issuer+"/ai/v1",
    OPENAI_API_KEYS="local-fixture",
    OPENAI_API_CONFIGS=json.dumps({"0":{"auth_type":"system_oauth","model_ids":["hhc-chat","gpt-6.1-terra"]}}),
    ENABLE_FORWARD_USER_INFO_HEADERS="true",
    FORWARD_USER_INFO_HEADER_JWT_SECRET=native_identity_key,
    FORWARD_USER_INFO_HEADER_JWT_EXPIRES_SECONDS="60",
    ENABLE_OLLAMA_API="false",
    VECTOR_DB="pgvector",
    EMBEDDING_ENGINE="openai",
    EMBEDDING_MODEL="text-embedding-3-small",
    EMBEDDING_OPENAI_API_BASE_URL=issuer+"/ai/v1",
    EMBEDDING_OPENAI_API_KEY=embedding_key,
    HF_HUB_OFFLINE="1",
    ENABLE_ADMIN_CHAT_ACCESS="false",
    ENABLE_WEBSOCKET_SUPPORT="true",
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
    ENABLE_MEMORY_BACKGROUND_REVIEW="true",
    MEMORIES_REVIEW_INTERVAL_TURNS="1",  # Force review in a short fixture, not the production cadence.
    ENABLE_TITLE_GENERATION="true",
    ENABLE_TAGS_GENERATION="true",
    ENABLE_FOLLOW_UP_GENERATION="true",
    USER_PERMISSIONS_CHAT_MULTIPLE_MODELS="true",
    ENABLE_TASKS="true",
    DEFAULT_MODEL_METADATA=json.dumps({"capabilities":{"builtin_tools":True},"builtinTools":{
        key:key in {"artifacts","automations","calendar","canvas","code_interpreter","memory","notes","skills",
                    "subagents","tasks","todos","web_search"}
        for key in ("artifacts","automations","calendar","canvas","channels","chats","code_interpreter","files",
                    "image_generation","knowledge","memory","models","notes","notifications","skills","subagents",
                    "tasks","time","todos","tools","user_input","users","video_generation","visualizations","web_search")}}),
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
        "insert into memory(id,user_id,content,created_at,updated_at) values(%s,%s,%s,%s,%s)",
        (uid(), id, memory_markers[i], n, n),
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

# Native system-model and memory review tasks run through the same authenticated
# OpenAI-compatible connection as chat. Two public model records emulate the
# official church aliases without any provider credentials.
for model_id in ("hhc-chat","gpt-6.1-terra"):
    c.execute(
        """INSERT INTO model(id,user_id,name,is_active,version_id,params,meta,created_at,updated_at)
           VALUES(%s,%s,%s,true,%s,%s,'{}',1,1)""",
        (model_id,ids[0],model_id,uid(),json.dumps({"system":"Fixture shared assistant rules","function_calling":"native"})),
    )
    c.execute(
        """INSERT INTO access_grant(id,resource_type,resource_id,principal_type,principal_id,permission,created_at)
           VALUES(%s,'model',%s,'user','*','read',1)""",
        (uid(),model_id),
    )
db.commit()

task_flags={"title_generation":True,"tags_generation":True,"follow_up_generation":True}


def submit(s, text, *, models=("hhc-chat",), memory=True, temporary=False, tasks=task_flags, chat_id=None, session_id=None, stream=False):
    user_message={"id":uid(),"role":"user","content":text,"timestamp":int(time.time()),"childrenIds":[]}
    messages=[{"role":"user","content":text}]
    requests_ids=[{"model_id":model,"message_id":uid(),"modelIdx":i} for i,model in enumerate(models)]
    session_id=session_id or uid()
    body=dict(model=models[0],messages=messages,stream=stream,session_id=session_id,parent_id=None,
              user_message=user_message,message_ids=requests_ids,features={"memory":memory},background_tasks=tasks)
    if temporary:
        body["chat_id"]="temporary:"+session_id+":"+uid()
    elif chat_id:
        body["chat_id"]=chat_id
    reply=s.post(origin+"/api/chat/completions",json=body,headers={"Origin":origin},timeout=30)
    return reply,requests_ids


def wait_for(check, label):
    for _ in range(80):
        if check():
            return
        time.sleep(.25)
    raise AssertionError(label)


def calls_for(text):
    with provider_lock:
        return [call for call in provider_calls if text in call[3]]


def seen(text,kinds):
    return set(kinds).issubset({call[1] for call in calls_for(text)})



# PostgreSQL state and the native API prove persisted title/tag/follow-up.
def persisted_tasks(s,chat,assistant):
    reply=s.get(origin+"/api/v1/chats/"+chat)
    if not reply.ok:
        return False
    data=reply.json()
    message=data.get("chat",{}).get("history",{}).get("messages",{}).get(assistant,{})
    with psycopg2.connect(os.environ["DATABASE_URL"]) as connection,connection.cursor() as cursor:
        cursor.execute("SELECT tag_id FROM resource_tag WHERE resource_type='chat' AND resource_id=%s",(chat,))
        tags={x[0] for x in cursor.fetchall()}
    return data.get("title")=="Fixture title" and "fixturetag" in tags and message.get("followUps")==["Fixture follow-up"]


def memory_contents(index):
    with psycopg2.connect(os.environ["DATABASE_URL"]) as connection,connection.cursor() as cursor:
        cursor.execute("SELECT content FROM memory WHERE user_id=%s",(ids[index],))
        return {x[0] for x in cursor.fetchall()}


owner,peer=sessions
reply,requests_ids=submit(owner,"fixture-owner-chat")
assert reply.ok,reply.status_code
owner_chat=reply.json()["chat_id"]
wait_for(lambda: seen("fixture-owner-chat",("chat","title","tags","follow_up","memory")),"official tasks did not reach owner provider")
wait_for(lambda:persisted_tasks(owner,owner_chat,requests_ids[0]["message_id"]),"title/tag/follow-up were not saved")
wait_for(lambda:"fixture-learned-0" in memory_contents(0),"memory review did not write")
wait_for(lambda:any(subject==subjects[0] and "fixture-learned-0" in text for subject,text in embedding_calls),
         "memory embedding did not carry owner identity")
assert memory_contents(1)=={memory_markers[1]}
assert all(call[0]==subjects[0] for call in calls_for("fixture-owner-chat"))
# A different account must never use someone else's saved conversation.
rejected,_=submit(peer,"fixture-cross-owner",chat_id=owner_chat,tasks=task_flags)
assert rejected.status_code in (401,403,404)
assert not calls_for("fixture-cross-owner")

# A temporary chat may generate an ephemeral follow-up; it must not persist
# title/tag or review memory, and its unique chat ID must never enter the DB.
before_temp=memory_contents(0)
socket=socketio.Client(http_session=owner)
socket.connect(origin,socketio_path="ws/socket.io",transports=["websocket"],
               auth={"token":owner.cookies.get("token")},wait_timeout=20)
try:
    socket_id=socket.get_sid("/")
    reply,_=submit(owner,"fixture-temporary-chat",temporary=True,session_id=socket_id)
    assert reply.ok,reply.status_code
    temp_chat=reply.json()["chat_id"]
    wait_for(lambda:seen("fixture-temporary-chat",("chat","follow_up")),"temporary reply/follow-up missing")
    time.sleep(1)
    assert not ({call[1] for call in calls_for("fixture-temporary-chat")}&{"memory","title","tags"})
    assert memory_contents(0)==before_temp
    assert owner.get(origin+"/api/v1/chats/"+temp_chat).status_code in (401,403,404)
finally:
    socket.disconnect()

# Side-by-side models use distinct requests and per-model message IDs.
reply,requests_ids=submit(peer,"fixture-two-models",models=("hhc-chat","gpt-6.1-terra"),memory=True)
assert reply.ok,reply.status_code
result=reply.json()
assert len(set(result["run_ids"]))==2 and len({x["message_id"] for x in requests_ids})==2
wait_for(lambda:{call[2] for call in calls_for("fixture-two-models") if call[1]=="chat"}=={"hhc-chat","gpt-6.1-terra"},"both models did not reach native provider")
assert all(call[0]==subjects[1] for call in calls_for("fixture-two-models"))
wait_for(lambda:persisted_tasks(peer,result["chat_id"],requests_ids[0]["message_id"]),"multi-model tasks missing")
wait_for(lambda:"fixture-learned-1" in memory_contents(1),"peer memory review did not write")
wait_for(lambda:any(subject==subjects[1] and "fixture-learned-1" in text for subject,text in embedding_calls),
         "peer memory embedding did not carry owner identity")
assert memory_contents(1)=={memory_markers[1],"fixture-learned-1"}
assert memory_contents(0)==before_temp

# Revocation at HHC before a scheduled background request keeps the native
# provider from executing that review, even before the local SCIM sync.
before_revocation=memory_contents(0)
reply,_=submit(owner,"fixture-revoke-on-reply",tasks={},memory=True)
assert reply.ok,reply.status_code
wait_for(lambda:(subjects[0],"memory") in provider_denied,"revoked background review did not reject")
assert not any(call[1]=="memory" for call in calls_for("fixture-revoke-on-reply"))
assert memory_contents(0)==before_revocation
native_revoked.remove(subjects[0])
print("Native OIDC task title/tags/follow-up/memory verified, temporary and cross-user isolation, two models and HHC revocation",flush=True)

# Native tool discovery and real execution through the OpenAI-compatible
# streaming loop: notes and folder task data stay with the owning user.
def invoke_productivity(s,index,marker,name,args):
    assert marker not in productivity_actions
    productivity_actions[marker]=(name,args)
    reply,_=submit(s,marker,memory=False,tasks={},stream=True)
    assert reply.ok,reply.status_code
    wait_for(lambda:(subjects[index],marker) in productivity_results,"native productivity tool did not complete")
    return productivity_results[(subjects[index],marker)]

note=invoke_productivity(owner,0,"fixture-productivity-note-create","manage_note",{
    "method":"create","title":"Fixture private note","content":"Synthetic note text","folder":False,"open":False})
assert note.get("status")=="success",note
note_url=origin+"/api/v1/notes/"+note["id"]
assert owner.get(note_url).json()["user_id"]==ids[0]
assert peer.get(note_url).status_code in (401,403,404)
assert requests.get(note_url).status_code in (401,403,404)
read=invoke_productivity(owner,0,"fixture-productivity-note-owner","manage_note",{"method":"view","note_id":note["id"],"open":False})
assert read["content"]=="Synthetic note text"
for index,s in ((0,owner),(1,peer)):
    result=invoke_productivity(s,index,"fixture-productivity-note-search-"+str(index),"search_notes",{"query":"Fixture private note"})
    assert (note["id"] in json.dumps(result))==(index==0)
denied=invoke_productivity(peer,1,"fixture-productivity-note-peer","manage_note",{"method":"view","note_id":note["id"],"open":False})
assert "error" in denied and "Synthetic note text" not in json.dumps(denied)
denied=invoke_productivity(peer,1,"fixture-productivity-note-peer-update","manage_note",{
    "method":"update","note_id":note["id"],"content":"Unexpected cross-owner change","open":False})
assert "error" in denied
assert "Unexpected cross-owner change" not in owner.get(note_url).text

folder=owner.post(origin+"/api/v1/folders/",json={"name":"Fixture private folder"},headers=same_origin)
assert folder.ok
folder_id=folder.json()["id"]
assert peer.get(origin+"/api/v1/folders/"+folder_id).status_code in (401,403,404)
task=invoke_productivity(owner,0,"fixture-productivity-task-create","manage_task",{
    "method":"create","folder":"Fixture private folder","task":{"title":"Fixture private task","description":"Synthetic task text"}})
assert task["title"]=="Fixture private task"
task_id=task["url"].rsplit("/",1)[1]
task_url=origin+"/api/v1/tasks/id/"+task_id
assert owner.get(task_url).json()["user_id"]==ids[0]
assert peer.get(task_url).status_code in (401,403,404)
assert requests.get(task_url).status_code in (401,403,404)
for index,s in ((0,owner),(1,peer)):
    result=invoke_productivity(s,index,"fixture-productivity-task-search-"+str(index),"search_tasks",{"query":"Fixture private task"})
    assert (task_id in json.dumps(result))==(index==0)
denied=invoke_productivity(peer,1,"fixture-productivity-task-peer","manage_task",{
    "method":"view","folder":"Fixture private folder","number":str(task["number"])})
assert "error" in denied and "Synthetic task text" not in json.dumps(denied)
denied=invoke_productivity(peer,1,"fixture-productivity-task-peer-update","manage_task",{
    "method":"update","folder":"Fixture private folder","number":str(task["number"]),"task":{"title":"Unexpected cross-owner change"}})
assert "error" in denied and owner.get(task_url).json()["title"]=="Fixture private task"
print("Native productivity six categories discovered; actual note and task create/search/read and cross-owner write denial verified",flush=True)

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
