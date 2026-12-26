"""One-time, create-only bootstrap from the verified publication receipt."""

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import time

GROUP = "hhc-ai-api"
API = "2025-07-01"
NAMES = {"migrate": "hhc-ai-api-migrate", "inference": GROUP, "webui": "hhc-webui"}
PINS = {
    "database",
    "migrate",
    "openai",
    "proxy",
    "cms",
    "assistant",
    "line",
    "pdf",
    "embedding",
    "eval",
    "webui",
}
BASE = {
    "platformGroup": "alive",
    "environmentName": "alive-env",
    "registryName": "alive",
    "vaultName": "alive-vault",
}


def require(value):
    if not value:
        raise ValueError("release boundary mismatch")


def images(lines):
    result = {}
    for line in lines:
        match = re.fullmatch(
            r"alive\.azurecr\.io/hhc-ai-(api|documents|webui)@sha256:([0-9a-f]{64})",
            line,
        )
        require(match and match[1] not in result)
        result[match[1]] = match[2]
    require(
        set(result) == {"api", "documents", "webui"} and len(set(result.values())) == 3
    )
    return result


def parameters(stage, pins, routes, builds, budget=""):
    require(stage in NAMES)
    require(
        isinstance(pins, dict)
        and all(
            isinstance(v, str) and re.fullmatch("[0-9a-f]{32}", v)
            for v in pins.values()
        )
    )
    args = dict(BASE, imageDigest=builds["api"])
    if budget:
        require(stage == "inference" and isinstance(budget, str))
        args["budgetJson"] = budget
    if stage == "webui":
        require(set(pins) == {"chat", "database", "session", "oidc", "document"})
        args.update(
            admission="bootstrap",
            webuiDigest=builds["webui"],
            versions={k: v for k, v in pins.items() if k != "document"},
            documents={
                "storage": "hhcaidocuments",
                "keyVersion": pins["document"],
                "workerDigest": builds["documents"],
            },
        )
    else:
        require(set(pins) == PINS)
        require(stage == "migrate" or isinstance(routes, dict) and "webui" in routes)
        args.update(
            modelAccount="bible-text-embedding-resource",
            activate=stage == "inference",
            versions=pins,
            routes=routes if stage == "inference" else {},
        )
    return {k: {"value": v} for k, v in args.items()}


def resource_id(subscription, stage):
    kind = "jobs" if stage == "migrate" else "containerApps"
    return f"/subscriptions/{subscription}/resourceGroups/{GROUP}/providers/Microsoft.App/{kind}/{NAMES[stage]}"


def verify_budget(props, args):
    (container,) = props["template"]["containers"]
    require(container["name"] == "inference")
    expected = args.get("budgetJson", {}).get("value", "")
    entries = [e for e in container["env"] if e["name"] == "AI_BUDGET_JSON"]
    require(entries == ([{"name": "AI_BUDGET_JSON", "value": expected}] if expected else []))


def preview(stage, subscription, plan, template, args, revision):
    require(plan.get("status") == "Succeeded" and not plan.get("error"))
    changes = [
        c for c in plan["changes"] if c["changeType"] not in ("Ignore", "NoChange")
    ]
    require(len(changes) == 1 and changes[0]["changeType"] == "Create")
    change = changes[0]
    require(change["resourceId"].lower() == resource_id(subscription, stage).lower())
    require(not change.get("before"))
    props = change["after"]["properties"]
    require(props["workloadProfileName"] == "Consumption")
    env = f"/subscriptions/{subscription}/resourceGroups/alive/providers/Microsoft.App/managedEnvironments/alive-env"
    field = "environmentId" if stage == "migrate" else "managedEnvironmentId"
    require(props[field].lower() == env.lower())
    cfg = props["configuration"]
    if stage == "migrate":
        require(cfg["triggerType"] == "Manual" and not cfg.get("ingress"))
    else:
        ingress = cfg["ingress"]
        require(ingress["external"] is False and ingress["allowInsecure"] is False)
        require(ingress["targetPort"] == (8081 if stage == "webui" else 8080))
    if stage == "inference":
        verify_budget(props, args)
    data = [stage, subscription, revision, template, args, change]
    return hashlib.sha256(
        json.dumps(data, sort_keys=True, separators=(",", ":")).encode()
    ).hexdigest()


def az(*cmd):
    p = subprocess.run(
        ["az", *cmd, "--only-show-errors", "-o", "json"],
        capture_output=True,
        text=True,
        timeout=720,
    )
    require(p.returncode == 0)
    return json.loads(p.stdout)


def wait(read):
    for _ in range(80):
        if read():
            return
        time.sleep(5)
    raise ValueError("timed out")


def telemetry():
    base = "http://k8se-otel.k8se-apps.svc.cluster.local:4317"
    name = NAMES["migrate"]
    return {
        "CONTAINERAPP_OTEL_TRACING_GRPC_ENDPOINT": base + "/v1/traces",
        "CONTAINERAPP_OTEL_LOGGING_GRPC_ENDPOINT": base + "/v1/logs",
        "CONTAINERAPP_OTEL_METRIC_GRPC_ENDPOINT": base + "/v1/metrics",
        "OTEL_EXPORTER_OTLP_ENDPOINT": base,
        "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc",
        "OTEL_SERVICE_NAME": name,
        "OTEL_RESOURCE_ATTRIBUTES": "service.instance.id=$(CONTAINER_APP_JOB_EXECUTION_NAME),service.namespace=alive-env,service.version="
        + name,
    }


def verify_migration(sub, job, runs, execution, digest, version):
    require(re.fullmatch("hhc-ai-api-migrate-[a-z0-9-]+", execution))
    require(len(runs) == 1 and runs[0]["name"] == execution)
    run = runs[0]["properties"]
    require(run["status"] == "Succeeded" and run.get("endTime"))
    verify_migration_job(sub, job, digest, version)
    verify_migration_container(run["template"], digest, execution=True)


def verify_migration_job(sub, job, digest, version):
    role = f"/subscriptions/{sub}/resourceGroups/{GROUP}/providers/Microsoft.ManagedIdentity/userAssignedIdentities/hhc-ai-api-migrate"
    identity = job["identity"]
    require(
        identity["type"] == "UserAssigned"
        and list(map(str.lower, identity["userAssignedIdentities"])) == [role.lower()]
    )
    config = job["properties"]["configuration"]
    require(config["triggerType"] == "Manual" and config["replicaRetryLimit"] == 0)
    (secret,) = config["secrets"]
    require(secret["name"] == "database" and secret["identity"].lower() == role.lower())
    require(
        secret["keyVaultUrl"]
        == "https://alive-vault.vault.azure.net/secrets/hhc-ai-api-migrate-database-url/"
        + version
    )
    verify_migration_container(job["properties"]["template"], digest)


def verify_migration_container(template, digest, execution=False):
    require(not template.get("initContainers"))
    (container,) = template["containers"]
    require(container["name"] == "migrate" and not container.get("command"))
    require(container["image"] == "alive.azurecr.io/hhc-ai-api@sha256:" + digest)
    require(container["args"] == ["migrate"])
    # Only executions may include the managed environment's telemetry block.
    entries = container["env"]
    expected = [{"name": "AI_DATABASE_URL", "secretRef": "database"}]
    if execution and len(entries) > 1:
        expected.extend({"name": k, "value": v} for k, v in telemetry().items())
    actual = [{k: v for k, v in item.items() if v is not None} for item in entries]
    require(
        sorted(actual, key=lambda e: e["name"])
        == sorted(expected, key=lambda e: e["name"])
    )


def main():
    env = os.environ
    sub, stage = env["SUBSCRIPTION"], env["STAGE"]
    require(az("account", "show")["id"] == sub)
    receipt = Path("receipt")
    require((receipt / "revision").read_text().strip() == env["GITHUB_SHA"])
    builds = images((receipt / "images").read_text().splitlines())
    pins = json.loads(env["PINS"])
    if stage == "webui":
        ui = json.loads(env["WEBUI_PINS"])
        require(pins["webui"] == ui["chat"])
        pins = ui
    args = parameters(stage, pins, json.loads(env["ROUTES"] or "{}"), builds, env.get("BOOTSTRAP_BUDGET", ""))
    evidence = [env["GITHUB_SHA"], builds]
    template = receipt / ("webui.json" if stage == "webui" else "main.json")
    arm = "https://management.azure.com"

    def endpoint(s):
        return arm + resource_id(sub, s)

    def get(url):
        return az("rest", "--method", "get", "--url", url + "?api-version=" + API)

    def ready(s):
        p = get(endpoint(s))["properties"]
        revision = p.get("latestReadyRevisionName")
        if not revision or p.get("latestRevisionName") != revision:
            return False
        ingress = p["configuration"]["ingress"]
        require(ingress["external"] is False and ingress["allowInsecure"] is False)
        if s == stage == "inference":
            verify_budget(p, args)
        actual = {c["image"] for c in p["template"]["containers"]}
        needed = ["api"] if s == "inference" else ["api", "documents", "webui"]
        require(
            actual
            == {"alive.azurecr.io/hhc-ai-" + k + "@sha256:" + builds[k] for k in needed}
        )
        return (
            get(endpoint(s) + "/revisions/" + revision)["properties"]["healthState"]
            == "Healthy"
        )

    def migration(execution):
        runs = get(endpoint("migrate") + "/executions")["value"]
        if not runs or runs[0]["properties"]["status"] in (
            "Processing",
            "Running",
            "Pending",
        ):
            return False
        verify_migration(
            sub,
            get(endpoint("migrate")),
            runs,
            execution,
            builds["api"],
            pins["migrate"],
        )
        return True

    if stage == "inference":
        require(migration(env["MIGRATION_EXECUTION"]))
        evidence.append(env["MIGRATION_EXECUTION"])
    elif stage == "webui":
        require(ready("inference"))
        server = get(endpoint("inference"))["properties"]
        (secret,) = [
            s for s in server["configuration"]["secrets"] if s["name"] == "webui"
        ]
        require(
            secret["keyVaultUrl"]
            == "https://alive-vault.vault.azure.net/secrets/hhc-ai-api-webui-token/"
            + pins["chat"]
        )
        evidence.append(server["latestReadyRevisionName"])
    options = [
        "--resource-group",
        GROUP,
        "--name",
        "hhc-bootstrap-" + stage,
        "--template-file",
        str(template),
        "--parameters",
        json.dumps(args),
    ]
    plan = az("deployment", "group", "what-if", *options, "--no-pretty-print")
    digest = preview(stage, sub, plan, json.loads(template.read_text()), args, evidence)
    print("Single private create", NAMES[stage], digest, flush=True)
    print("Verified publication digests", builds)
    if not env.get("REVIEWED"):
        return
    require(env["REVIEWED"] == digest)
    result = az("deployment", "group", "create", *options)
    require(result["properties"]["provisioningState"] == "Succeeded")
    if stage == "migrate":
        execution = az(
            "rest",
            "--method",
            "post",
            "--url",
            endpoint(stage) + "/start?api-version=" + API,
        )["name"]
        require(re.fullmatch("hhc-ai-api-migrate-[a-z0-9-]+", execution))
        wait(lambda: migration(execution))
        print("Verified migration execution", execution)
    else:
        wait(lambda: ready(stage))
    print("Verified", NAMES[stage])


if __name__ == "__main__":
    try:
        main()
    except Exception:
        raise SystemExit(
            "Private bootstrap stopped. Check preview, prerequisite and workload state."
        ) from None
