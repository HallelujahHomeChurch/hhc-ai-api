"""One reviewed change per step. The migration overrides one execution, never the Job."""
from copy import deepcopy
import hashlib
import json
import os
from pathlib import Path
import re

import bootstrap as b
from bootstrap import az, require
import mcp_release as mcp
import nas_files_release as files
import nas_service_release as nas
import webui_account as ui
import worker_release as worker

JOB = "8eeb99f66c66b353118408c8f9d0bd9ec121b553e941522c335e18b89dac5e4b"
INFERENCE_BASE = "8bf103e72b4f8b97458db7d2848d498e04da230e404cf3a332b01f453a5c03f5"
ACCOUNT = "c25676c570151e677364c969a957a34daea9539676e105fb702416378a16ebff"
USAGE = "f794ca043d8404ca80bfb9b2da31f9839c9032665b56111c1a234eeeffa842c4"
FORWARD = {"name": "ENABLE_FORWARD_USER_INFO_HEADERS", "value": "true"}
# Expected images before the step. Roll back consumers before providers.
STAGES = {
    "usage-migrate": ("migrate", False, False),
    "usage-inference": ("inference", False, False),
    "usage-webui": ("webui", True, False),
    "usage-webui-rollback": ("webui", True, True),
    "usage-inference-rollback": ("inference", True, False),
    "worker-migrate": ("migrate", False, True),
    "worker-inference": ("inference", False, True),
    "worker-inference-rollback": ("inference", True, True),
    **{stage: (mcp.DISPATCH.get(stage, "webui"), True, True) for stage in worker.STATES},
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


def verify_app(app, sub, kind, digest, forwarding, bindings, change=None, after=False):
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
        projected = change.project(app, after) if change else app
        nas.verify(projected, sub, digest, *bindings, "restricted",
                   chat_digest=change.chat_digest(after) if change else None)
        chat = files.index(projected["properties"]["template"]["containers"])["chat"]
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


def source_images(stage, target, change):
    _, upgraded, forwarding = STAGES[stage]
    require(bool(change) == (stage in worker.STATES))
    if change:
        require(change.stage == stage and change.target == target)
        require(change.usage == USAGE)
        if change.dispatch_pin:
            require(change.dispatch_pin not in (INFERENCE_BASE, JOB, ACCOUNT))
            if mcp.DISPATCH[stage] == "inference":
                return change.api, change.account_base
        return change.api, change.before
    if stage.startswith("worker-"):
        require(target != USAGE)
        return target if upgraded else USAGE, USAGE
    return target if upgraded else INFERENCE_BASE, target if forwarding else ACCOUNT


def preview(apps, sub, stage, sha, target, bindings, proof, change=None):
    kind, upgraded, forwarding = STAGES[stage]
    require(re.fullmatch("[0-9a-f]{40}", sha) and re.fullmatch("[0-9a-f]{64}", target))
    require(target not in (INFERENCE_BASE, JOB, ACCOUNT))
    require(bool(proof) == (kind == "migrate" or stage in ("usage-inference", "worker-inference")))
    api, account = source_images(stage, target, change)
    verify_app(apps["inference"], sub, "inference", api, False, bindings)
    verify_app(apps["webui"], sub, "webui", account, forwarding, bindings, change)
    inference = apps["inference"]["properties"]["configuration"]
    web = apps["webui"]["properties"]
    account_env = files.index(files.index(web["template"]["containers"])["account"]["env"])
    require(re.fullmatch(r"hhc-ai-api\.internal\.[a-z0-9-]+\.[a-z0-9-]+\.azurecontainerapps\.io",
                         inference["ingress"]["fqdn"]))
    require(account_env["HHC_AI_URL"]["value"] == "https://" + inference["ingress"]["fqdn"])
    require(account_env["AI_WEBUI_TOKEN"]["secretRef"] == "chat")
    require(files.index(inference["secrets"])["webui"]["keyVaultUrl"]
            == files.index(web["configuration"]["secrets"])["chat"]["keyVaultUrl"])
    if kind == "migrate":
        body = proof["body"]
    elif change:
        app = deepcopy(apps[kind])
        body = change.patch(app)
        verify_app(app, sub, kind, change.after, True, bindings, change, after=True)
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
            new = (USAGE if forwarding else INFERENCE_BASE) if upgraded else target
            containers["inference"]["image"] = ui.image("inference", new)
        verify_app(app, sub, kind, new, not forwarding, bindings)
        body = {"properties": {"template": t}}
    evidence = [sha, stage, target, proof, body]
    if change and change.mcp:
        evidence.append(change.mcp.ids)
        if change.dispatch_pin:
            evidence.append(change.dispatch_pin)
    for app in (apps["inference"], apps["webui"]):
        p = app["properties"]
        evidence.extend([app["id"], p["latestReadyRevisionName"], app["identity"],
                         p["configuration"], p["template"]])
    return hashlib.sha256(json.dumps(evidence, sort_keys=True).encode()).hexdigest(), body


def main():
    env = os.environ
    stage, sub, sha = env["STAGE"], env["SUBSCRIPTION"], env["GITHUB_SHA"]
    kind, _, forwarding = STAGES[stage]
    rollback = stage.endswith("-rollback")
    execution = env.get("MIGRATION_EXECUTION", "")
    require(bool(execution) == (stage in ("usage-inference", "worker-inference")))
    require(az("account", "show")["id"] == sub and Path("receipt/revision").read_text().strip() == sha)
    publication = b.images(Path("receipt/images").read_text().splitlines())
    target = publication["api"]
    raw = env.pop("WORKER_BINDING", "")
    require(bool(raw) == (stage in worker.STATES))
    mcp_pins = env.pop("MCP_VERSION_PINS", "")
    require(bool(mcp_pins) == (stage in mcp.STATES))
    dispatch_pin = env.pop("DISPATCH_ACCOUNT_BASE", "")
    native_base = env.pop("NATIVE_BASE", "")
    mcp_desired = env.pop("MCP_CONFIG_DESIRED", "")
    runtime_base = env.pop("WEBUI_RUNTIME_BASE", "")
    use_runtime = stage in mcp.FULL_WEB_SEARCH or worker.python_profile(stage, target, runtime_base)
    runtime_target = publication["webui"] if use_runtime else ""
    require(bool(dispatch_pin) == (stage in mcp.DISPATCH and stage not in mcp.NATIVE_UI))
    require(bool(native_base) == (stage in mcp.NATIVE_UI))
    require(bool(mcp_desired) == (stage in mcp.CONFIG_STAGES))
    require(not runtime_base or stage in (*mcp.CONFIG_STAGES, *mcp.PERSONAL_FILES, *mcp.VISION, *mcp.PYTHON_UI, *mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI))
    admission = env.pop("ACCOUNT_WEBUI_PRIVATE_SECRET_VERSION", "")
    require(not admission or stage in (*mcp.AUTOMATION_UI, *mcp.CONFIG_STAGES))
    change = worker.Transition(stage, sub, target, raw, mcp_pins, dispatch_pin, native_base, mcp_desired,
                               runtime_target, runtime_base, admission) if raw else None
    dispatch_pin = native_base or dispatch_pin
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

    def active(app, name, digest, enabled, reverting=False, after=False):
        rev = verify_app(app, sub, name, digest, enabled, bindings, change, after)
        revision = read(name, "/revisions/" + rev)
        template = app["properties"]["template"]
        if name == "webui":
            files.verify_active(revision, template, digest, reverting,
                                chat_digest=change.chat_digest(after) if change else None)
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
        if change and change.mcp:
            change.mcp.verify_role(az("identity", "show", "--name", "hhc-ai-api-" + mcp.ROLE,
                                      "--resource-group", b.GROUP))
        if change and change.file_profile:
            caller = az("identity", "show", "--name", "hhc-ai-api-caller-webui", "--resource-group", b.GROUP)
            assigned = files.normalized_identity(apps["webui"]["identity"])["userAssignedIdentities"].get(change.caller)
            require(caller["id"].lower() == change.caller and assigned and
                    all(assigned.get(k) and assigned[k] == caller[k] for k in ("clientId", "principalId")))
        api, account = source_images(stage, target, change)
        active(apps["inference"], "inference", api, False, rollback and kind == "inference")
        active(apps["webui"], "webui", account, forwarding, rollback and kind == "webui")
        if stage in (mcp.CLEANUP, mcp.AUTOMATION_CLEANUP, *mcp.CONFIG_CLEANUPS):
            mcp.only_current(read("webui", "/revisions"), apps["webui"]["properties"]["latestReadyRevisionName"])
        proof = None
        if kind == "migrate" or execution:
            job, runs = read("migrate"), read("migrate", "/executions")
            body = migration(sub, job, runs, target, pins["migrate"], execution)
            proof = dict(body=body, execution=execution, prior=sorted(r["name"] for r in runs["value"]),
                         job=job["properties"]["configuration"], template=job["properties"]["template"],
                         identity=job["identity"])
        return (*preview(apps, sub, stage, sha, target, bindings, proof, change), apps)

    digest, body, apps = prepare()
    if kind == "migrate":
        print(stage, "one execution override only", JOB, "->", target, flush=True)
    else:
        baseline = ACCOUNT if kind == "webui" else (USAGE if forwarding else INFERENCE_BASE)
        old, new = (target, baseline) if rollback else (baseline, target)
        if change:
            old, new = change.before, change.after
            if stage in mcp.CONFIG_STAGES:
                binding = change.mcp
                print("Native MCP config only. API pinned", change.api, "account", target, flush=True)
                print("WebUI runtime pinned", change.chat_digest(False), flush=True)
                for label, pins_binding in (("Current baseline", binding.current), ("Desired", binding.desired)):
                    print(label, [(ref["name"], ref["keyVaultUrl"].rsplit("/", 1)[1]) for ref in pins_binding.refs
                                  if ref["name"] in {pins_binding.names.get("catalog"), pins_binding.names.get(mcp.CANVA)}], flush=True)
                print("Active mounts", binding.active(after=True).volume["secrets"], "unused refs",
                      "removed" if stage in mcp.CONFIG_CLEANUPS else "retained pending cleanup", flush=True)
            elif stage in mcp.INTEGRATED:
                print("Integrated native MCP, skills and memory settings.",
                      "Inference pinned", change.api, "account image and reviewed chat environment only", flush=True)
            elif stage in mcp.MEMORY_DEFAULT:
                print("Native memory default. Inference pinned", change.api, "account image and",
                      worker.INTERFACE, "memory=true" if not rollback else "memory=false", flush=True)
            elif stage in mcp.BRANDING:
                print("WebUI browser branding: account image only. Inference pinned", change.api, flush=True)
            elif stage in mcp.VISION_API:
                print("Vision inference image only. Text attachment WebUI pinned", change.account_base,
                      "chat pinned", change.chat_before, flush=True)
            elif stage in mcp.PYTHON_UI:
                print("Browser Python opt-in, pyodide only, server execution disabled. Interpreter",
                      "disabled" if rollback else "enabled", "chat", change.chat_before, "->", change.chat_after,
                      "inference pinned", change.api, flush=True)
            elif stage in mcp.AUTOMATION_UI:
                print("Account admission version", admission, flush=True)
                print("Owner schedules", "remove detached reference" if stage == mcp.AUTOMATION_CLEANUP else
                      ("detach and disable" if rollback else "enable with one pinned private Account reference"),
                      "chat", change.chat_before, "->", change.chat_after, "inference pinned", change.api, flush=True)
            elif stage in mcp.SUBAGENT_UI:
                print("Foreground subagents", "disabled" if rollback else "enabled",
                      "account + chat image, reviewed environment only; chat", change.chat_before, "->", change.chat_after,
                      "inference pinned", change.api, flush=True)
            elif stage in mcp.VISION_UI:
                print("Vision account image, DEFAULT_MODEL_METADATA vision and ALLOWED_FILE_EXTENSIONS png,jpg,jpeg",
                      "disabled" if rollback else "enabled", "chat pinned", change.chat_before,
                      "inference pinned", change.api, flush=True)
            elif stage in mcp.PERSONAL_FILES:
                print("Native files", "disabled" if rollback else "enabled", "hhcaidocuments/webui-files",
                      "chat pinned", change.chat_before, "inference pinned", change.api, flush=True)
            elif stage in mcp.FULL_WEB_SEARCH:
                print("Native full runtime and search profile. Inference pinned", change.api,
                      "chat", change.chat_before, "->", change.chat_after, flush=True)
            elif stage in mcp.NATIVE:
                print("Native function calling stage. API baseline", worker.PERSONAL_BASE,
                      "account baseline", change.account_base, flush=True)
            elif stage in mcp.PERSONAL:
                print("Personal MCP account image only. Inference pinned", change.api, flush=True)
            elif dispatch_pin:
                print("Image only. Pinned MCP account", dispatch_pin, "original API", worker.BOUND_IMAGE,
                      "same publication for both images", target, flush=True)
            elif change.mcp:
                print("MCP account only, dedicated identity lifecycle None, 5 pinned references,",
                      "worker unchanged, inference pinned", change.api,
                      change.mcp.source, "->", change.mcp.destination, flush=True)
            elif stage in worker.IMAGE_ONLY:
                print("account image only, binding unchanged, inference pinned", change.api, flush=True)
            elif change.source == change.destination:
                print("account image and temporary chat enforcement only, binding unchanged, inference pinned", change.api, flush=True)
            else:
                print("HHC_WORKER_TOKEN account only", change.source, "->", change.destination, flush=True)
        print(stage, apps[kind]["properties"]["latestReadyRevisionName"], old, "->", new, flush=True)
        if kind == "webui" and not change:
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
    delta = body["properties"]
    expected_config = {**old_props["configuration"], **delta.get("configuration", {})}
    expected_template = delta.get("template", old_props["template"])
    cleanup = stage in (worker.CLEANUP, mcp.CLEANUP, mcp.AUTOMATION_CLEANUP, *mcp.CONFIG_CLEANUPS)
    expected_identity = previous["identity"]
    if change and change.mcp:
        expected_identity = change.mcp.expected_identity(expected_identity)

    def normalized_config(config):
        result = files.normalized_config(config)
        if change and change.mcp:
            result["identitySettings"].sort(key=lambda setting: setting["identity"])
        return result

    def ready():
        current = read(kind)
        p = current["properties"]
        if ((not cleanup and p["latestReadyRevisionName"] == old_props["latestReadyRevisionName"])
                or p["latestRevisionName"] != p["latestReadyRevisionName"]
                or p["provisioningState"] != "Succeeded" or p["runningStatus"] != "Running"):
            return False
        actual_config = normalized_config(p["configuration"])
        if cleanup and actual_config == normalized_config(old_props["configuration"]):
            require(files.normalized_identity(current["identity"]) == files.normalized_identity(previous["identity"]))
            return False
        require(files.normalized_identity(current["identity"]) == files.normalized_identity(expected_identity))
        require(actual_config == normalized_config(expected_config))
        require(files.normalize(p["template"]) == files.normalize(expected_template))
        active(current, kind, new, bool(change) or not rollback, after=True)
        if stage in mcp.CONFIG_CLEANUPS:
            mcp.only_current(read("webui", "/revisions"), p["latestReadyRevisionName"])
        if dispatch_pin:
            other = "webui" if kind == "inference" else "inference"
            sibling = read(other)
            prior = apps[other]
            require(files.normalized_identity(sibling["identity"]) == files.normalized_identity(prior["identity"]))
            now, then = sibling["properties"], prior["properties"]
            require(now["latestReadyRevisionName"] == then["latestReadyRevisionName"]
                    and normalized_config(now["configuration"]) == normalized_config(then["configuration"])
                    and files.normalize(now["template"]) == files.normalize(then["template"]))
            active(sibling, other, change.account_base if kind == "inference" else change.api, other == "webui", after=True)
        elif change:
            active(read("inference"), "inference", change.api, False)
        return True

    try:
        files.patch(url(kind), body)
        b.wait(ready)
    except Exception:
        ui.serving(read(kind, "/revisions/" + old_props["latestReadyRevisionName"]),
                   old, kind == "inference", chat_digest=change.chat_digest(False) if change and kind == "webui" else None)
        print("Previous revision healthy at 100%. Check rollout state before retrying.", flush=True)
        raise
    print("Verified", kind, new)


if __name__ == "__main__":
    try:
        main()
    except Exception:
        raise SystemExit("Private release stopped. Check revision and execution history before retrying.") from None
