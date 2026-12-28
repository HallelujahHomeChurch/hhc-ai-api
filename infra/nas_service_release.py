"""Personal reader -> service reader. No secret values in the release process."""
from copy import deepcopy
import hashlib
import json
import re

from bootstrap import require
import nas_files_release as n

DEPLOY, ROLLBACK, CLEANUP = "nas-ro", "nas-ro-rollback", "nas-ro-cleanup"
GLOBAL, STAFF = "webui-global", "webui-staff"
ACCOUNT, ACCOUNT_ROLLBACK = "nas-ro-scope", "nas-ro-scope-rollback"
# Last verified account image with staff admission and the RO mount.
RO_BASE = "a75ab9ad011f58d2a9102c71497404964003aa1963b093c73e0a51370696bdc4"
RO_STAGES = (DEPLOY, ROLLBACK, CLEANUP, ACCOUNT, ACCOUNT_ROLLBACK)
# One change per approval. Keep the RO reference until its mount is gone.
STAGES = {
    GLOBAL: ("n2", "global"),
    GLOBAL + "-rollback": ("global", "n2"),
    STAFF: ("global", "staff"),
    STAFF + "-rollback": ("staff", "global"),
    DEPLOY: ("staff", "ro"),
    ROLLBACK: ("ro", "detached"),
    CLEANUP: ("detached", "staff"),
    ACCOUNT: ("ro", "restricted"),
    ACCOUNT_ROLLBACK: ("restricted", "ro"),
}
PREFIX_HASH = "ee89a1c02bc9232cdb520e879513cb209544262dc6ef5bc81871108335858494"
ROOT_HASH = "37a3a68de252016ef79416988389b78926033c80c96d3a6c50eee9b04f1e609c"
SCOPE_HASH = "e754b8042d06f3d73f9a50a87f5e8799a6d1e4113c8a1ee9de0f53771cc3e6de"
GUIDE_HASH = "293533df5e302762e8ebb7e4c54782124402fcb3e407142205ae829a0239e5c0"
MOUNT = {"volumeName": "nas-ro", "mountPath": "/run/secrets/nas-ro"}
VOLUME = {"name": "nas-ro", "storageType": "Secret",
          "secrets": [{"secretRef": "nas-ro-password", "path": "password"}]}


def binding(raw):
    def unique(pairs):
        require(len(dict(pairs)) == len(pairs))
        return dict(pairs)

    x = json.loads(raw, object_pairs_hook=unique)
    require(set(x) == {"roots", "prefix", "version"})
    require(hashlib.sha256(x["prefix"].encode()).hexdigest() == PREFIX_HASH)
    require(re.fullmatch("[0-9a-f]{32}", x["version"]))
    roots = x["roots"]
    require(isinstance(roots, list) and len(roots) == len(set(roots)) == 15)
    require(all(p.startswith("/") and p.count("/") == 1 and p.isprintable() for p in roots))
    require(hashlib.sha256("\n".join(sorted(roots)).encode()).hexdigest() == ROOT_HASH)
    return x


def scoped_env(x):
    # Positions are relative to the pinned, sorted predecessor inventory only.
    before = sorted(x["roots"])
    require(len(before) == 15 and hashlib.sha256("\n".join(before).encode()).hexdigest() == ROOT_HASH)
    roots = [name for i, name in enumerate(before) if i not in (5, 13, 14)]
    require(hashlib.sha256("\n".join(roots).encode()).hexdigest() == SCOPE_HASH)
    guide = x.get("guide", "")
    require(hashlib.sha256(guide.encode()).hexdigest() == GUIDE_HASH)
    return json.dumps(roots, ensure_ascii=False, separators=(",", ":")), dict(name="NAS_SERVICE_RO_GUIDE", value=guide)


def additions(sub, x):
    secret = dict(name="nas-ro-password", identity=n.identity(sub, "nas-files"),
                  keyVaultUrl=x["prefix"] + x["version"])
    env = [dict(name="NAS_SERVICE_RO_"+key, value=value) for key, value in (
        ("ENABLED", "true"),
        ("ROOTS", json.dumps(x["roots"], ensure_ascii=False, separators=(",", ":"))))]
    return secret, env


def verify(app, sub, digest, b, x, state, chat_digest=None):
    # Prove that removing just the approved delta yields the exact N2 contract.
    projected = deepcopy(app)
    p = projected["properties"]
    t = p["template"]
    account = n.index(t["containers"])["account"]
    admission = n.index(account["env"])["WEBUI_ADMISSION"]
    mode = "bootstrap" if state in ("n2", "global") else "staff"
    require(admission == dict(name="WEBUI_ADMISSION", value=mode))
    admission["value"] = "bootstrap"
    if state == "restricted":
        roots, guide = scoped_env(x)
        account["env"].remove(guide)
        entry = n.index(account["env"])["NAS_SERVICE_RO_ROOTS"]
        require(entry["value"] == roots)
        entry["value"] = additions(sub, x)[1][1]["value"]
        state = "ro"
    if state in ("ro", "detached"):
        secret, env = additions(sub, x)
        secrets = p["configuration"]["secrets"]
        entry = n.index(secrets).get(secret["name"])
        require(entry and {**entry, "identity": entry["identity"].lower()} ==
                {**secret, "identity": secret["identity"].lower()})
        secrets.remove(entry)
        if state == "ro":
            t["volumes"].remove(VOLUME)
            account["volumeMounts"].remove(MOUNT)
            for item in env:
                account["env"].remove(item)
            account["env"].append(dict(name="NAS_FILES_ROOT", value=b["root"]))
    n.verify(projected, sub, digest, b, True, True, chat_digest=chat_digest)


def digests(stage, target, b):
    if stage in (ACCOUNT, ACCOUNT_ROLLBACK):
        require(target != RO_BASE)
        return (RO_BASE, target) if stage == ACCOUNT else (target, RO_BASE)
    source, dest = STAGES[stage]
    return (b["accountDigest"] if source == "n2" else target,
            b["accountDigest"] if dest == "n2" else target)


def preview(app, sub, stage, sha, target, b, x):
    require(stage in STAGES and re.fullmatch("[0-9a-f]{40}", sha))
    require(re.fullmatch("[0-9a-f]{64}", target) and target not in (b["accountDigest"], n.BASE))
    require((x is not None) == (stage in RO_STAGES))
    p = app["properties"]
    rev = p["latestReadyRevisionName"]
    require(re.fullmatch("hhc-webui--[a-z0-9-]+", rev) and rev == p["latestRevisionName"])
    require(p["provisioningState"] == "Succeeded" and p["runningStatus"] == "Running")
    source, dest = STAGES[stage]
    old, new = digests(stage, target, b)
    verify(app, sub, old, b, x, source)
    expected = deepcopy(app)
    q = expected["properties"]
    t = q["template"]
    account = n.index(t["containers"])["account"]
    delta = {} if stage == CLEANUP else {"template": t}
    if stage in (ACCOUNT, ACCOUNT_ROLLBACK):
        roots, guide = scoped_env(x)
        entry = n.index(account["env"])["NAS_SERVICE_RO_ROOTS"]
        if stage == ACCOUNT:
            entry["value"] = roots
            account["env"].append(guide)
        else:
            account["env"].remove(guide)
            entry["value"] = additions(sub, x)[1][1]["value"]
    if old != new:
        account["image"] = n.image("account", new)
    elif stage in (STAFF, STAFF + "-rollback"):
        n.index(account["env"])["WEBUI_ADMISSION"]["value"] = "staff" if stage == STAFF else "bootstrap"
    else:
        secret, env = additions(sub, x)
        root = dict(name="NAS_FILES_ROOT", value=b["root"])
        secrets = q["configuration"]["secrets"]
        if stage == DEPLOY:
            account["env"].remove(root)
            account["env"].extend(env)
            account["volumeMounts"].append(deepcopy(MOUNT))
            t["volumes"].append(deepcopy(VOLUME))
            secrets.append(secret)
        elif stage == ROLLBACK:
            for item in env:
                account["env"].remove(item)
            account["env"].append(root)
            account["volumeMounts"].remove(MOUNT)
            t["volumes"].remove(VOLUME)
        else:
            secrets.remove(n.index(secrets)[secret["name"]])
        if stage != ROLLBACK:
            delta["configuration"] = {"secrets": secrets}
    verify(expected, sub, new, b, x, dest)
    body = {"properties": delta}
    evidence = [app["id"], rev, stage, sha, target, app["identity"], p["configuration"],
                p["template"], b, x, body]
    return hashlib.sha256(json.dumps(evidence, sort_keys=True).encode()).hexdigest(), body, expected
