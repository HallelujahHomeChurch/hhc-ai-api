"""Offline, read-only review for an existing inference revision. Never calls Azure."""

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

from bootstrap import images, require, resource_id


def preflight(template, routes, policy):
    subprocess.run(
        ["go", "test", "-count=1", "-run", "^TestBootstrapRoutes$", "."],
        env=dict(os.environ, GOPROXY="off", GOTOOLCHAIN="auto", GOWORK="off",
                 BOOTSTRAP_TEMPLATE=str(template), BOOTSTRAP_ROUTES=routes,
                 BOOTSTRAP_BUDGET=policy),
        check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    )


def review(current, receipt, requested, subscription, commit, validate=preflight):
    require(subscription and current["id"].lower() == resource_id(subscription, "inference").lower())
    require(re.fullmatch("[0-9a-f]{40}", commit)
            and (receipt / "revision").read_text().strip() == commit)
    require(requested.strip() and current["name"] == "hhc-ai-api")
    props = current["properties"]
    revision = props["latestReadyRevisionName"]
    require(revision and revision == props["latestRevisionName"])
    config = props["configuration"]
    require(config["activeRevisionsMode"] == "Single")
    ingress = config["ingress"]
    require(ingress["external"] is False and ingress["allowInsecure"] is False
            and ingress["targetPort"] == 8080
            and ingress["traffic"] == [{"latestRevision": True, "weight": 100}])
    require(not props["template"].get("initContainers"))
    (container,) = props["template"]["containers"]
    require(container["name"] == "inference")
    require(re.fullmatch(r"alive\.azurecr\.io/hhc-ai-api@sha256:[0-9a-f]{64}", container["image"]))
    path = receipt / "main.json"
    template = json.loads(path.read_text())
    require(template["parameters"]["budgetJson"]["defaultValue"] == "")
    digest = images((receipt / "images").read_text().splitlines())["api"]
    target = "alive.azurecr.io/hhc-ai-api@sha256:" + digest
    env = {}
    for item in container["env"]:
        name = item["name"]
        require(name not in env)
        env[name] = item.get("value")
    for name, key in (("OPENAI", "openAIAllowance"), ("AZURE", "azureAllowance")):
        require(env[f"AI_{name}_MONTHLY_MICROS"] == str(template["variables"][key]))
    routes = env["AI_ROUTES_JSON"]
    previous = env.get("AI_BUDGET_JSON", "")
    require(isinstance(previous, str))
    if previous:
        validate(path, routes, previous)
    validate(path, routes, requested)
    # No in-place change to image and policy in one step. Re-run against
    # the observed ready revision after updating the binary alone.
    step = ("image-only" if container["image"] != target else
            "unchanged" if previous == requested else "drain-before-policy")
    evidence = [commit, hashlib.sha256(path.read_bytes()).hexdigest(), current["id"], revision, container["image"], target,
                template["variables"]["openAIAllowance"], template["variables"]["azureAllowance"],
                routes, previous, requested, step]
    fingerprint = hashlib.sha256(json.dumps(evidence).encode()).hexdigest()
    return {"next": step, "review": fingerprint}


if __name__ == "__main__":
    try:
        commit = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
        subprocess.run([sys.executable, "-B", "infra/check.py", "receipt/main.json", "receipt/webui.json"],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        print(json.dumps(review(json.load(sys.stdin), Path("receipt"), os.environ["BOOTSTRAP_BUDGET"],
                                os.environ["SUBSCRIPTION"], commit)))
    except Exception:
        raise SystemExit("Budget preview stopped. Verify receipt, current revision and policy.") from None
