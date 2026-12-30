"""Gated release of one account image and its isolated NAS identity."""

from copy import deepcopy
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess

from bootstrap import API, GROUP, az, images, require, resource_id, wait
from webui_account import BASELINE, check, image, serving, skill_access


DEPLOY = "nas-files"
ROLLBACK = "nas-files-rollback"
CLEANUP = "nas-files-cleanup"
FILES = {"server-ca": "server-ca.pem", "client-cert": "client.pem", "client-key": "client.key"}
BASE_KEYS = {
    "chat": "hhc-ai-api-webui-token",
    "database": "hhc-webui-database-url",
    "session": "hhc-webui-session",
    "oidc": "hhc-webui-oidc",
    "document-key": "hhc-webui-document-key",
}
MOUNT = {"volumeName": "nas-files", "mountPath": "/run/secrets/nas-files-relay"}
VOLUME = {"name": "nas-files", "storageType": "Secret", "secrets": [
    {"secretRef": "nas-files-" + name, "path": path} for name, path in sorted(FILES.items())
]}
VAULT = "https://alive-vault.vault.azure.net/secrets/"
BASE = BASELINE["account"]


def identity(sub, name):
    return (f"/subscriptions/{sub}/resourceGroups/{GROUP}/providers/"
            "Microsoft.ManagedIdentity/userAssignedIdentities/hhc-ai-api-" + name)


def binding(raw):
    def unique(pairs):
        require(len(dict(pairs)) == len(pairs))
        return dict(pairs)

    b = json.loads(raw, object_pairs_hook=unique)
    require(set(b) == {"clientId", "principalId", "versions", "relay", "root", "accountDigest"})
    require(re.fullmatch("[0-9a-f]{64}", b["accountDigest"]) and b["accountDigest"] != BASE)
    for key in ("clientId", "principalId"):
        require(re.fullmatch("[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}", b[key]))
    require(set(b["versions"]) == set(FILES))
    require(all(re.fullmatch("[0-9a-f]{32}", p) for p in b["versions"].values()))
    ip = ipaddress.IPv4Address(b["relay"])
    require(any(ip in ipaddress.ip_network(c) for c in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))
    path = b["root"]
    require(path.startswith("/") and path.isprintable() and len(path.encode()) <= 4096)
    require(all(s and not s.startswith(".") for s in path.split("/")[1:]))
    require(not set(path).intersection("*?\\%"))
    return b


def additions(sub, b):
    role = identity(sub, "nas-files")
    secrets = [dict(name="nas-files-" + name, identity=role,
                    keyVaultUrl=VAULT + "hhc-webui-nas-files-" + name + "/" + b["versions"][name])
               for name in FILES]
    settings = [dict(identity=role, lifecycle="None")]
    env = [dict(name="NAS_FILES_" + k, value=v)
           for k, v in [("ENABLED", "true"), ("RELAY_IP", b["relay"]), ("ROOT", b["root"])]]
    return secrets, settings, env


def index(items):
    result = {e["name"]: e for e in items}
    require(len(result) == len(items))
    return result


def normalized_identity(identity):
    ids = identity["userAssignedIdentities"]
    folded = {k.lower(): v for k, v in ids.items()}
    require(len(ids) == len(folded))
    return {**identity, "userAssignedIdentities": folded}


def normalized_config(cfg):
    value = deepcopy(cfg)
    value["identitySettings"] = value.get("identitySettings") or []
    for item in value["identitySettings"] + value["secrets"] + value["registries"]:
        item["identity"] = item["identity"].lower()
    value["secrets"].sort(key=lambda s: s["name"])
    return value


def verify(app, sub, digest, b, attached, mounted, chat_digest=None):
    require(app["id"].lower() == resource_id(sub, "webui").lower())
    p = app["properties"]
    account = check(p, digest, chat_digest=chat_digest)
    require(not account.get("command"))
    require(index(account["env"]).get("WEBUI_ADMISSION") == dict(name="WEBUI_ADMISSION", value="bootstrap"))
    t = p["template"]
    skill_access(t, "webui-account")
    cfg = normalized_config(p["configuration"])
    caller, role = identity(sub, "caller-webui").lower(), identity(sub, "nas-files").lower()
    require(app["identity"]["type"] == "UserAssigned")
    ids = normalized_identity(app["identity"])["userAssignedIdentities"]
    require(set(ids) == ({caller, role} if attached else {caller}))
    if attached:
        require(all(ids[role][k] == b[k] for k in ("clientId", "principalId")))
    (reg,) = cfg["registries"]
    require(reg["identity"].lower() == caller and reg["server"] == "alive.azurecr.io")
    secrets, settings, env = additions(sub, b)
    for ref in settings + secrets:
        ref["identity"] = ref["identity"].lower()
    require(cfg["identitySettings"] == (settings if attached else []))
    by_name = index(cfg["secrets"])
    for name, key in BASE_KEYS.items():
        s = by_name.pop(name)
        require(s["identity"].lower() == caller and set(s) == {"name", "identity", "keyVaultUrl"})
        require(re.fullmatch(re.escape(VAULT + key + "/") + "[0-9a-f]{32}", s["keyVaultUrl"]))
    require(by_name == (index(secrets) if attached else {}))
    require(normalize(t).get("volumes", []) == ([VOLUME] if mounted else []))
    for c in t["containers"]:
        enabled = mounted and c["name"] == "account"
        require((c.get("volumeMounts") or []) == ([MOUNT] if enabled else []))
        entries = index(c.get("env") or [])
        require(not any((v.get("secretRef") or "").startswith("nas-") for v in entries.values()))
        require({k: v for k, v in entries.items() if k.startswith("NAS_")} == (index(env) if enabled else {}))
    return account


def preview(app, sub, stage, sha, target, b):
    require(stage in (DEPLOY, ROLLBACK, CLEANUP) and target != BASE and b["accountDigest"] == target)
    require(re.fullmatch("[0-9a-f]{40}", sha) and re.fullmatch("[0-9a-f]{64}", target))
    p = app["properties"]
    rev = p["latestReadyRevisionName"]
    require(re.fullmatch("hhc-webui--[a-z0-9-]+", rev) and rev == p["latestRevisionName"])
    require(p["provisioningState"] == "Succeeded" and p["runningStatus"] == "Running")
    old = target if stage == ROLLBACK else BASE
    new = target if stage == DEPLOY else BASE
    expected = deepcopy(app)
    account = verify(expected, sub, old, b, stage != DEPLOY, stage == ROLLBACK)
    t = expected["properties"]["template"]
    config = expected["properties"]["configuration"]
    delta = {}
    body = {"properties": delta}
    secrets, settings, env = additions(sub, b)
    if stage != CLEANUP:
        account["image"] = image("account", new)
        if stage == DEPLOY:
            account["env"].extend(env)
            account["volumeMounts"] = [deepcopy(MOUNT)]
            t["volumes"] = [deepcopy(VOLUME)]
        else:
            account["env"] = [item for item in account["env"] if item not in env]
            account["volumeMounts"] = []
            t["volumes"] = []
        delta["template"] = t
    if stage != ROLLBACK:
        role = identity(sub, "nas-files")
        ids = expected["identity"]["userAssignedIdentities"]
        if stage == DEPLOY:
            ids[role] = {k: b[k] for k in ("clientId", "principalId")}
            config["secrets"].extend(secrets)
            config["identitySettings"] = settings
        else:
            role = next(k for k in ids if k.lower() == role.lower())
            del ids[role]
            config["secrets"] = [s for s in config["secrets"] if s["name"] in BASE_KEYS]
            config["identitySettings"] = []
        # PATCH only the one UAMI. Explicit null detaches it during cleanup.
        body["identity"] = dict(type="UserAssigned", userAssignedIdentities={
            **{k: {} for k in ids}, role: {} if stage == DEPLOY else None})
        delta["configuration"] = {k: config[k] for k in ("secrets", "identitySettings")}
    verify(expected, sub, new, b, stage != CLEANUP, stage == DEPLOY)
    evidence = [app["id"], rev, stage, sha, target, app["identity"], p["configuration"],
                p["template"], b, body]
    return hashlib.sha256(json.dumps(evidence, sort_keys=True).encode()).hexdigest(), body, expected


def verify_active(revision, template, digest, rollback=False, chat_digest=None, document_digest=None):
    serving(revision, digest, rollback_source=rollback, chat_digest=chat_digest, document_digest=document_digest)
    # ARM injects probes and normalizes resource and scale defaults in
    # revision GETs. Compare the actual mounts, arguments and env exactly.
    live, desired = [normalize(t) for t in (revision["properties"]["template"], template)]
    require(not live.get("initContainers") and live.get("volumes") == desired.get("volumes"))
    containers = index(live["containers"])
    for c in desired["containers"]:
        require(all(containers[c["name"]].get(k) == c.get(k)
                    for k in ("image", "args", "command", "env", "volumeMounts")))
        if document_digest == "integrated":
            require(all(containers[c["name"]]["resources"].get(k) == c["resources"].get(k)
                        for k in ("cpu", "memory")))


def patch(url, body):
    # Keep paths, addresses and environment values out of argv and logs.
    subprocess.run(["az", "rest", "--method", "patch", "--url", url, "--body", "@/dev/stdin",
                    "--only-show-errors", "-o", "none"], input=json.dumps(body).encode(),
                   capture_output=True, check=True, timeout=180)


def main():
    env = os.environ
    sub, sha, stage = env["SUBSCRIPTION"], env["GITHUB_SHA"], env["STAGE"]
    import nas_service_release as service
    b = binding(env.pop("NAS_BINDING"))
    raw = env.pop("NAS_RO_BINDING", "")
    x = service.binding(raw) if stage in service.RO_STAGES else None
    require(not raw or x is not None)
    if stage in (service.ACCOUNT, service.ACCOUNT_ROLLBACK):
        x["guide"] = env.pop("NAS_GUIDE", "")
    require(az("account", "show")["id"] == sub)
    require(Path("receipt/revision").read_text().strip() == sha)
    published = images(Path("receipt/images").read_text().splitlines())["api"]
    extended = stage in service.STAGES
    rollback = stage.endswith("-rollback")
    cleanup = stage in (CLEANUP, service.CLEANUP)
    if extended:
        target = published
        source, result = service.digests(stage, target, b)
    else:
        target = published if stage == DEPLOY else b["accountDigest"]
        source = target if rollback else BASE
        result = target if stage == DEPLOY else BASE
    base = "https://management.azure.com"
    url = base + resource_id(sub, "webui")
    suffix = "?api-version=" + API

    def read(path=""):
        return az("rest", "--method", "get", "--url", url + path + suffix)

    def prepare():
        uami = az("identity", "show", "--name", "hhc-ai-api-nas-files", "--resource-group", GROUP)
        require(uami["id"].lower() == identity(sub, "nas-files").lower())
        require(all(uami[k] == b[k] for k in ("clientId", "principalId")))
        current = read()
        plan = (service.preview(current, sub, stage, sha, target, b, x) if extended else
                preview(current, sub, stage, sha, target, b))
        revision = current["properties"]["latestReadyRevisionName"]
        verify_active(read("/revisions/" + revision), current["properties"]["template"],
                      source, rollback)
        return plan

    digest, body, expected = prepare()
    print("Account only", stage, source, "->", result, "preview", digest, flush=True)
    if not env["REVIEWED"]:
        return
    require(env["REVIEWED"] == digest and prepare()[0] == digest)
    ep = expected["properties"]

    def ready():
        actual = read()
        p = actual["properties"]
        rev = p["latestReadyRevisionName"]
        if (rev != p["latestRevisionName"] or p["provisioningState"] != "Succeeded"
                or p["runningStatus"] != "Running"
                or (not cleanup and rev == ep["latestReadyRevisionName"])):
            return False
        if cleanup and (normalized_identity(actual["identity"]) != normalized_identity(expected["identity"])
                        or normalized_config(p["configuration"]) != normalized_config(ep["configuration"])):
            return False
        if extended:
            service.verify(actual, sub, result, b, x, service.STAGES[stage][1])
        else:
            verify(actual, sub, result, b, not cleanup, stage == DEPLOY)
        require(normalized_config(p["configuration"]) == normalized_config(ep["configuration"]))
        require(normalized_identity(actual["identity"]) == normalized_identity(expected["identity"]))
        require(normalize(p["template"]) == normalize(ep["template"]))
        verify_active(read("/revisions/" + rev), p["template"], result)
        return True

    try:
        patch(url + suffix, body)
        wait(ready)
    except Exception:
        old = ep["latestReadyRevisionName"]
        serving(read("/revisions/" + old), source)
        print("Previous revision healthy at 100%. Verify app-level settings separately.", flush=True)
        raise
    print("Single healthy WebUI revision verified", flush=True)


def normalize(template):
    t = deepcopy(template)
    if not t.get("volumes"):
        t.pop("volumes", None)
    t.get("volumes", []).sort(key=lambda v: v["name"])
    for volume in t.get("volumes", []):
        volume["secrets"].sort(key=lambda s: s["secretRef"])
    for container in t["containers"]:
        if not container.get("volumeMounts"):
            container.pop("volumeMounts", None)
        else:
            container["volumeMounts"].sort(key=lambda m: m["volumeName"])
    return t


if __name__ == "__main__":
    try:
        main()
    except Exception:
        raise SystemExit("WebUI release stopped. Review revision, identity and release evidence.") from None
