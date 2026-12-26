"""One reviewed change per step. The migration overrides one execution, never the Job."""
from copy import deepcopy
import hashlib
import json
import os
from pathlib import Path
import re

import bootstrap as b
from bootstrap import az, require
import nas_files_release as files
import nas_service_release as nas
import webui_account as ui

JOB = "8eeb99f66c66b353118408c8f9d0bd9ec121b553e941522c335e18b89dac5e4b"
INFERENCE_BASE = "8bf103e72b4f8b97458db7d2848d498e04da230e404cf3a332b01f453a5c03f5"
ACCOUNT = "c25676c570151e677364c969a957a34daea9539676e105fb702416378a16ebff"
FORWARD = {"name": "ENABLE_FORWARD_USER_INFO_HEADERS", "value": "true"}
# Expected images before the step. Roll back consumers before providers.
STAGES = {
    "usage-migrate": ("migrate", False, False),
    "usage-inference": ("inference", False, False),
    "usage-webui": ("webui", True, False),
    "usage-webui-rollback": ("webui", True, True),
    "usage-inference-rollback": ("inference", True, False),
}


def environment_id(sub):
    return f"/subscriptions/{sub}/resourceGroups/alive/providers/Microsoft.App/managedEnvironments/alive-env".lower()


def migration(sub, job, runs, target, pin, execution=""):
    require(job["id"].lower() == b.resource_id(sub, "migrate").lower())
    b.verify_migration_job(sub, job, JOB, pin)
    p = job["properties"]
    c = p["configuration"]
    require(p["environmentId"].lower() == environment_id(sub))
    require(p["provisioningState"] == "Succeeded" and c["replicaTimeout"] == 120
            and c["manualTriggerConfig"] == {"parallelism": 1, "replicaCompletionCount": 1})
    (container,) = p["template"]["containers"]
    require(not p["template"].get("volumes") and not container.get("volumeMounts"))
    require(not runs.get("nextLink"))
    expected = ui.image("inference", target)
    matches = []
    for item in runs["value"]:
        r = item["properties"]
        require(r["status"] in ("Succeeded", "Failed", "Stopped") and r.get("endTime"))
        if any(x.get("image") == expected for x in r["template"]["containers"]):
            matches.append(item)
    if execution:
        require(re.fullmatch(r"hhc-ai-api-migrate-[a-z0-9-]+", execution))
        (item,) = matches
        require(item["name"] == execution and item["properties"]["status"] == "Succeeded")
        b.verify_migration_container(item["properties"]["template"], target, execution=True)
    else:
        require(not matches)
    # JobExecutionTemplate accepts the container list, not the Job resource.
    return {"containers": [dict(name="migrate", image=expected, args=["migrate"],
                                resources={"cpu": 0.25, "memory": "0.5Gi"},
                                env=[dict(name="AI_DATABASE_URL", secretRef="database")])]}


def verify_app(app, sub, kind, digest, forwarding, bindings):
    require(app["id"].lower() == b.resource_id(sub, kind).lower())
    p = app["properties"]
    require(p["managedEnvironmentId"].lower() == environment_id(sub))
    rev = p["latestReadyRevisionName"]
    require(re.fullmatch(b.NAMES[kind] + r"--[a-z0-9-]+", rev) and rev == p["latestRevisionName"]
            and p["provisioningState"] == "Succeeded" and p["runningStatus"] == "Running")
    if kind == "inference":
        c = ui.check(p, digest, True)
        env = files.index(c["env"])
        require(not c.get("args") and not c.get("command") and "AI_BUDGET_JSON" not in env)
        require(env["AI_WEBUI_TOKEN"]["secretRef"] == "webui")
        require(env["AI_OPENAI_MONTHLY_MICROS"]["value"] == "10000000"
                and env["AI_AZURE_MONTHLY_MICROS"]["value"] == "5000000")
        require(json.loads(env["AI_ROUTES_JSON"]["value"]) == json.loads(os.environ["ROUTES"]))
    else:
        nas.verify(app, sub, digest, *bindings, "restricted")
        chat = files.index(p["template"]["containers"])["chat"]
        env = files.index(chat["env"])
        require(not chat.get("command") and not chat.get("args"))
        require(env.get(FORWARD["name"]) == (FORWARD if forwarding else None))
        require(not any(k.upper().endswith("_PROXY") or k.upper().startswith(("OPENAI_", "FORWARD_USER_INFO_"))
                        and k not in ("OPENAI_API_BASE_URLS", "OPENAI_API_KEYS") for k in env))
        for key, value in {
            "HOST": "127.0.0.1", "OPENAI_API_BASE_URLS": "http://127.0.0.1:8082",
            "OPENAI_API_KEYS": "local-only", "ENABLE_DIRECT_CONNECTIONS": "false",
            "ENABLE_OPENAI_API_PASSTHROUGH": "false", "ENABLE_OLLAMA_API": "false",
            "ENABLE_PERSISTENT_CONFIG": "false", "ENABLE_TOOL_SERVERS": "false",
            "ENABLE_WEB_SEARCH": "false", "ENABLE_PLUGINS": "false",
        }.items():
            require(env[key] == dict(name=key, value=value))
    return rev


def preview(apps, sub, stage, sha, target, bindings, proof):
    kind, upgraded, forwarding = STAGES[stage]
    require(re.fullmatch("[0-9a-f]{40}", sha) and re.fullmatch("[0-9a-f]{64}", target))
    require(target not in (INFERENCE_BASE, JOB, ACCOUNT))
    require(bool(proof) == (kind == "migrate" or stage == "usage-inference"))
    for name, digest in (("inference", target if upgraded else INFERENCE_BASE),
                         ("webui", target if forwarding else ACCOUNT)):
        verify_app(apps[name], sub, name, digest, forwarding, bindings)
    inference = apps["inference"]["properties"]["configuration"]
    web = apps["webui"]["properties"]
    account_env = files.index(files.index(web["template"]["containers"])["account"]["env"])
    require(re.fullmatch(r"hhc-ai-api\.internal(?:\.[a-z0-9-]+\.[a-z0-9-]+\.azurecontainerapps\.io)?",
                         inference["ingress"]["fqdn"]))
    require(account_env["HHC_AI_URL"]["value"] == "https://" + inference["ingress"]["fqdn"])
    require(account_env["AI_WEBUI_TOKEN"]["secretRef"] == "chat")
    require(files.index(inference["secrets"])["webui"]["keyVaultUrl"]
            == files.index(web["configuration"]["secrets"])["chat"]["keyVaultUrl"])
    if kind == "migrate":
        body = proof["body"]
    else:
        app = deepcopy(apps[kind])
        t = app["properties"]["template"]
        containers = files.index(t["containers"])
        if kind == "webui":
            chat = containers["chat"]["env"]
            if forwarding:
                chat.remove(FORWARD)
            else:
                chat.append(FORWARD.copy())
            new = ACCOUNT if forwarding else target
            containers["account"]["image"] = ui.image("account", new)
        else:
            new = INFERENCE_BASE if upgraded else target
            containers["inference"]["image"] = ui.image("inference", new)
        verify_app(app, sub, kind, new, not forwarding, bindings)
        body = {"properties": {"template": t}}
    evidence = [sha, stage, target, proof, body]
    for app in (apps["inference"], apps["webui"]):
        p = app["properties"]
        evidence.extend([app["id"], p["latestReadyRevisionName"], app["identity"],
                         p["configuration"], p["template"]])
    return hashlib.sha256(json.dumps(evidence, sort_keys=True).encode()).hexdigest(), body


def main():
    env = os.environ
    stage, sub, sha = env["STAGE"], env["SUBSCRIPTION"], env["GITHUB_SHA"]
    kind, upgraded, forwarding = STAGES[stage]
    rollback = stage.endswith("-rollback")
    execution = env.get("MIGRATION_EXECUTION", "")
    require(bool(execution) == (stage == "usage-inference"))
    require(az("account", "show")["id"] == sub and Path("receipt/revision").read_text().strip() == sha)
    target = b.images(Path("receipt/images").read_text().splitlines())["api"]
    pins = json.loads(env["PINS"])
    b.parameters("migrate", pins, {}, {"api": target})
    base = files.binding(env.pop("NAS_BINDING"))
    ro = nas.binding(env.pop("NAS_RO_BINDING"))
    ro["guide"] = env.pop("NAS_GUIDE")
    bindings = base, ro

    def url(name, path=""):
        return "https://management.azure.com" + b.resource_id(sub, name) + path + "?api-version=" + b.API

    def read(name, path=""):
        return az("rest", "--method", "get", "--url", url(name, path))

    def active(app, name, digest, enabled, reverting=False):
        rev = verify_app(app, sub, name, digest, enabled, bindings)
        revision = read(name, "/revisions/" + rev)
        template = app["properties"]["template"]
        if name == "webui":
            files.verify_active(revision, template, digest, reverting)
        else:
            ui.serving(revision, digest, True, reverting)
            live = revision["properties"]["template"]
            require(not live.get("initContainers"))
            for key in ("args", "command", "env", "volumeMounts"):
                require(live["containers"][0].get(key) == template["containers"][0].get(key))

    def prepare():
        apps = {name: read(name) for name in ("webui", "inference")}
        role = az("identity", "show", "--name", "hhc-ai-api-nas-files", "--resource-group", b.GROUP)
        require(role["id"].lower() == files.identity(sub, "nas-files").lower()
                and all(role[k] == base[k] for k in ("clientId", "principalId")))
        active(apps["inference"], "inference", target if upgraded else INFERENCE_BASE, False, rollback)
        active(apps["webui"], "webui", target if forwarding else ACCOUNT, forwarding,
               stage == "usage-webui-rollback")
        proof = None
        if kind == "migrate" or execution:
            job, runs = read("migrate"), read("migrate", "/executions")
            body = migration(sub, job, runs, target, pins["migrate"], execution)
            proof = dict(body=body, execution=execution, prior=sorted(r["name"] for r in runs["value"]),
                         job=job["properties"]["configuration"], template=job["properties"]["template"],
                         identity=job["identity"])
        return (*preview(apps, sub, stage, sha, target, bindings, proof), apps)

    digest, body, apps = prepare()
    if kind == "migrate":
        print(stage, "one execution override only", JOB, "->", target, flush=True)
    else:
        old = ACCOUNT if kind == "webui" else INFERENCE_BASE
        print(stage, apps[kind]["properties"]["latestReadyRevisionName"],
              target if rollback else old, "->", old if rollback else target, flush=True)
        if kind == "webui":
            print(FORWARD["name"], "removed" if rollback else "true (loopback only)", flush=True)
    print("Review SHA256", digest, flush=True)
    if not env["REVIEWED"]:
        return
    require(env["REVIEWED"] == digest and prepare()[0] == digest)
    if kind == "migrate":
        run = az("rest", "--method", "post", "--url", url(kind, "/start"),
                 "--body", json.dumps(body))["name"]
        require(re.fullmatch("hhc-ai-api-migrate-[a-z0-9-]+", run))
        print("Migration requested. Do not replay:", run, flush=True)

        def completed():
            runs = read(kind, "/executions")
            match = [r for r in runs["value"] if r["name"] == run]
            if not match or not match[0]["properties"].get("endTime"):
                return False
            migration(sub, read(kind), runs, target, pins["migrate"], run)
            return True

        b.wait(completed)
        print("Verified migration execution", run)
        return

    previous = apps[kind]
    old_props = previous["properties"]
    baseline = ACCOUNT if kind == "webui" else INFERENCE_BASE
    new = baseline if rollback else target

    def ready():
        current = read(kind)
        p = current["properties"]
        if (p["latestReadyRevisionName"] == old_props["latestReadyRevisionName"]
                or p["latestRevisionName"] != p["latestReadyRevisionName"]
                or p["provisioningState"] != "Succeeded" or p["runningStatus"] != "Running"):
            return False
        require(files.normalized_identity(current["identity"]) == files.normalized_identity(previous["identity"]))
        require(files.normalized_config(p["configuration"]) == files.normalized_config(old_props["configuration"]))
        require(files.normalize(p["template"]) == files.normalize(body["properties"]["template"]))
        active(current, kind, new, not rollback)
        return True

    try:
        files.patch(url(kind), body)
        b.wait(ready)
    except Exception:
        ui.serving(read(kind, "/revisions/" + old_props["latestReadyRevisionName"]),
                   target if rollback else baseline, kind == "inference")
        print("Previous revision healthy at 100%. Check rollout state before retrying.", flush=True)
        raise
    print("Verified", kind, new)


if __name__ == "__main__":
    try:
        main()
    except Exception:
        raise SystemExit("Usage release stopped. Check revision and execution history before retrying.") from None
