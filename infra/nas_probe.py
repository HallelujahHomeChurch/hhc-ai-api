"""Create one reviewed manual discovery job. No DSM credentials or WebUI changes."""
import copy
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess

from bootstrap import API, GROUP, az, images, require, wait, telemetry

NAME = "hhc-ai-api-nas-probe"
FILES = {"server-ca": "server-ca.pem", "client-cert": "client.pem", "client-key": "client.key"}


def parameters(relay, pins, digest):
    ip = ipaddress.IPv4Address(relay)
    require(any(ip in ipaddress.ip_network(cidr) for cidr in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))
    require(isinstance(pins, dict) and set(pins) == set(FILES))
    require(all(re.fullmatch("[0-9a-f]{32}", pin) for pin in pins.values()))
    require(re.fullmatch("[0-9a-f]{64}", digest))
    return {k: {"value": v} for k, v in dict(relay=relay, versions=pins, imageDigest=digest).items()}


def verify_template(template, args, execution=False):
    require(not template.get("initContainers"))
    if not execution or "volumes" in template:
        (volume,) = template["volumes"]
        require(volume["name"] == "relay" and volume["storageType"] == "Secret")
        require(sorted(volume["secrets"], key=lambda s: s["path"]) ==
                sorted([dict(secretRef=k, path=v) for k, v in FILES.items()], key=lambda s: s["path"]))
    (c,) = template["containers"]
    require(c["name"] == "probe" and not c.get("command") and not c.get("probes"))
    require(c["image"] == "alive.azurecr.io/hhc-ai-api@sha256:" + args["imageDigest"]["value"])
    require(c["args"] == ["nas-ready"])
    if not execution or "volumeMounts" in c:
        require(c["volumeMounts"] == [dict(volumeName="relay", mountPath="/run/secrets/nas-relay")])
    expected = [dict(name="NAS_RELAY_IP", value=args["relay"]["value"])]
    if execution:
        allowed = {k: v.replace("hhc-ai-api-migrate", NAME) for k, v in telemetry().items()}
        expected.extend(e for e in c["env"] if e["name"] in allowed and e == dict(name=e["name"], value=allowed[e["name"]]))
    require(sorted(c["env"], key=lambda e: e["name"]) == sorted(expected, key=lambda e: e["name"]))


def job_id(sub):
    return f"/subscriptions/{sub}/resourceGroups/{GROUP}/providers/Microsoft.App/jobs/{NAME}"


def verify_job(job, sub, args):
    role = job_id(sub).split("/providers/")[0] + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities/" + NAME
    identity = job["identity"]
    require(identity["type"] == "UserAssigned")
    require(list(map(str.lower, identity["userAssignedIdentities"])) == [role.lower()])
    props = job["properties"]
    require(props["workloadProfileName"] == "Consumption")
    require(props["environmentId"].lower() ==
            f"/subscriptions/{sub}/resourceGroups/alive/providers/Microsoft.App/managedEnvironments/alive-env".lower())
    cfg = props["configuration"]
    require(cfg["triggerType"] == "Manual" and not cfg.get("ingress"))
    require(cfg["replicaRetryLimit"] == 0 and cfg["replicaTimeout"] == 60)
    require(cfg["manualTriggerConfig"] == dict(parallelism=1, replicaCompletionCount=1))
    (setting,) = cfg["identitySettings"]
    require(setting["identity"].lower() == role.lower() and setting["lifecycle"] == "None")
    (reg,) = cfg["registries"]
    require(reg["server"] == "alive.azurecr.io" and reg["identity"].lower() == role.lower())
    require(not reg.get("username") and not reg.get("passwordSecretRef"))
    require(sorted(s["name"] for s in cfg["secrets"]) == sorted(FILES))
    for secret in cfg["secrets"]:
        key = secret["name"]
        require(not secret.get("value") and secret["identity"].lower() == role.lower())
        require(secret["keyVaultUrl"] == "https://alive-vault.vault.azure.net/secrets/hhc-webui-nas-" +
                key + "/" + args["versions"]["value"][key])
    verify_template(props["template"], args)


def preview(plan, sub, args, revision, template):
    require(plan["status"] == "Succeeded" and not plan.get("error"))
    (change,) = [c for c in plan["changes"] if c["changeType"] not in ("Ignore", "NoChange")]
    require(change["changeType"] == "Create" and not change.get("before"))
    require(change["resourceId"].lower() == job_id(sub).lower())
    # ARM what-if masks the three names and their volume mappings. Only
    # reconstruct this exact shape from the independently pinned CI template.
    # The raw response remains part of the digest. Live GETs never use this.
    job = copy.deepcopy(change["after"])
    cfg = job["properties"]["configuration"]
    if any(s["name"] == "*******" for s in cfg["secrets"]):
        require(hashlib.sha256(json.dumps(template, sort_keys=True).encode()).hexdigest() ==
                "36c52a838e1fbde75f325bd62d4ecc274ea6ab0c1cad1ce2c0bf3f110d0d749b")
        bindings = template["variables"]["bindings"]
        (volume,) = job["properties"]["template"]["volumes"]
        require(volume["secrets"] == [dict(secretRef="*******", path="*******")] * len(bindings))
        require([s["name"] for s in cfg["secrets"]] == ["*******"] * len(bindings))
        for secret, binding in zip(cfg["secrets"], bindings):
            secret["name"] = binding["name"]
        volume["secrets"] = [dict(secretRef=b["name"], path=b["path"]) for b in bindings]
    verify_job(job, sub, args)
    return hashlib.sha256(json.dumps([revision, template, args, change], sort_keys=True).encode()).hexdigest()


def main():
    env = os.environ
    sub = env["SUBSCRIPTION"]
    require(az("account", "show")["id"] == sub)
    receipt = Path("receipt")
    revision = (receipt / "revision").read_text().strip()
    require(revision == env["GITHUB_SHA"])
    builds = images((receipt / "images").read_text().splitlines())
    args = parameters(env["RELAY"], json.loads(env["NAS_PINS"]), builds["api"])
    path = receipt / "nas.json"
    opts = ["--resource-group", GROUP, "--name", NAME, "--template-file", str(path),
            "--parameters", json.dumps(args)]
    plan = az("deployment", "group", "what-if", *opts, "--no-pretty-print")
    digest = preview(plan, sub, args, revision, json.loads(path.read_text()))
    print("Create manual discovery job and run once", NAME, builds["api"], digest, flush=True)
    if not env.get("REVIEWED"):
        return
    require(env["REVIEWED"] == digest)
    require(az("deployment", "group", "create", *opts)["properties"]["provisioningState"] == "Succeeded")

    def request(path=""):
        url = "https://management.azure.com" + job_id(sub) + path + "?api-version=" + API
        return az("rest", "--method", "get", "--url", url)

    verify_job(request(), sub, args)
    require(request("/executions")["value"] == [])
    # A successful asynchronous start need not include a response body.
    url = "https://management.azure.com" + job_id(sub) + "/start?api-version=" + API
    subprocess.run(["az", "rest", "--method", "post", "--url", url, "-o", "none"],
                   check=True, capture_output=True, timeout=120)
    name = None

    def done():
        nonlocal name
        runs = request("/executions")["value"]
        if not runs:
            return False
        (run,) = runs
        if name is None:
            name = run["name"]
            require(re.fullmatch(NAME + "-[a-z0-9-]+", name))
        require(run["name"] == name)
        props = run["properties"]
        if props["status"] in ("Processing", "Running", "Pending"):
            return False
        require(props["status"] == "Succeeded" and props.get("endTime"))
        verify_template(props["template"], args, execution=True)
        return True

    wait(done)
    verify_job(request(), sub, args)
    print("Verified discovery execution", name)


if __name__ == "__main__":
    try:
        main()
    except Exception:
        raise SystemExit("Discovery stopped. Inspect the reviewed job and execution state before retrying.") from None
