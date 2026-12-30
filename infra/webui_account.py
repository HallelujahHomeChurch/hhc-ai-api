"""Review one private revision at a time for shared inference and WebUI."""

from copy import deepcopy
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess

from bootstrap import API, az, images, require, resource_id, wait

# Immutable baseline of the previous verified private release, also used for rollback.
BASELINE = {
    "account": "ebc0e16bceefd78c688b26ba83cdd3dc3a5a2de85764c9487dd03125712bc2ab",
    "chat": "e7b26cf32ea8da300350b606927c69861aa91177a99bea4541ef02238370e220",
    "document-worker": "4214b622dfa745e258514c4cee3e1bd355f4e929573c22a9c7a3aaf043b82e1d",
}
INFERENCE = "ebc0e16bceefd78c688b26ba83cdd3dc3a5a2de85764c9487dd03125712bc2ab"
CHAT_STAGES = ("chat-models", "chat-rollback")
KINDS = {
    "inference": "api",
    "account": "api",
    "chat": "webui",
    "document-worker": "documents",
}


def image(name, digest):
    require(re.fullmatch("[0-9a-f]{64}", digest))
    return f"alive.azurecr.io/hhc-ai-{KINDS[name]}@sha256:{digest}"


def change_routes(container, stage):
    (entry,) = [v for v in container["env"] if v["name"] == "AI_ROUTES_JSON"]
    routes = json.loads(entry["value"])
    tiers = json.loads(Path(__file__).with_name("chat_routes.json").read_text())
    require(set(tiers) == {"webui", "webui_sol", "webui_astra", "webui_terra"})
    expected = json.loads(os.environ["ROUTES"])
    require(all(expected[k] == v for k, v in tiers.items()))
    require(stage in CHAT_STAGES and routes == expected)


def check(p, current, inference=False, chat_digest=None):
    config = p["configuration"]
    ingress = config["ingress"]
    require(
        config["activeRevisionsMode"] == "Single"
        and ingress["external"] is False
        and ingress["allowInsecure"] is False
        and ingress["targetPort"] == (8080 if inference else 8081)
        and ingress["traffic"] == [{"latestRevision": True, "weight": 100}]
    )
    template = p["template"]
    require(not template.get("revisionSuffix") and not template.get("initContainers"))
    if inference:
        require(
            template["scale"]["minReplicas"] == 1
            and template["scale"]["maxReplicas"] == 2
        )
        (container,) = template["containers"]
        require(
            container["name"] == "inference"
            and container["image"] == image("inference", current)
        )
        return container
    require(template["scale"]["minReplicas"] == template["scale"]["maxReplicas"] == 1)
    containers = template["containers"]
    require(len(containers) == 3)
    require(
        {c["name"]: c["image"] for c in containers}
        == {k: image(k, v) for k, v in dict(BASELINE, account=current, chat=chat_digest or BASELINE["chat"]).items()}
    )
    (account,) = [c for c in containers if c["name"] == "account"]
    require(account["args"] == ["webui-auth"])
    return account


SINGLE = {"name": "USER_PERMISSIONS_CHAT_MULTIPLE_MODELS", "value": "false"}


SKILLS = {"name": "USER_PERMISSIONS_WORKSPACE_SKILLS_ACCESS", "value": "true"}


def skill_access(template, stage):
    (chat,) = [c for c in template["containers"] if c["name"] == "chat"]
    env = chat["env"]
    require({"name": "ENABLE_PERSISTENT_CONFIG", "value": "false"} in env)
    require(SINGLE in env)
    matches = [v for v in env if v["name"] == SKILLS["name"]]
    require(stage in ("webui-account", "webui-rollback") and matches == [SKILLS])


def preview(app, rid, stage, commit, published):
    inference = stage in CHAT_STAGES
    require(inference or stage in ("webui-account", "webui-rollback"))
    require(app["id"].lower() == rid.lower())
    old, new = (INFERENCE if inference else BASELINE["account"]), published
    require(old != new)
    if stage in ("webui-rollback", "chat-rollback"):
        old, new = new, old
    p = deepcopy(app["properties"])
    rev = p["latestReadyRevisionName"]
    require(
        re.fullmatch(
            r"hhc-ai-api--[a-z0-9-]+" if inference else r"hhc-webui--[a-z0-9-]+", rev
        )
    )
    require(
        p["provisioningState"] == "Succeeded"
        and p["runningStatus"] == "Running"
        and p["latestRevisionName"] == rev
    )
    container = check(p, old, inference)
    if inference:
        change_routes(container, stage)
    else:
        # After NAS enrolment, use the release path that checks the mount,
        # managed identity and admission mode even when rolling back.
        require(not p["template"].get("volumes"))
        skill_access(p["template"], stage)
    container["image"] = image(container["name"], new)
    body = {"properties": {"template": p["template"]}}
    data = [rid, stage, commit, rev, old, body, p["configuration"], app["identity"]]
    digest = hashlib.sha256(
        json.dumps(data, sort_keys=True, separators=(",", ":")).encode()
    ).hexdigest()
    return digest, body, rev, old, new


def serving(revision, digest, inference=False, rollback_source=False, chat_digest=None, document_digest=None):
    p = revision["properties"]
    require(
        (
            p["healthState"] == "Healthy"
            or rollback_source
            and p["healthState"] == "Unhealthy"
        )
        and p["active"] is True
        and p["trafficWeight"] == 100
    )
    cs = p["template"]["containers"]
    if inference:
        require(
            len(cs) == 1
            and cs[0]["name"] == "inference"
            and cs[0]["image"] == image("inference", digest)
        )
        return
    expected = dict(BASELINE, account=digest, chat=chat_digest or BASELINE["chat"],
                    **{"document-worker": document_digest or BASELINE["document-worker"]})
    if document_digest == "integrated":
        del expected["document-worker"]
    require(len(cs) == len(expected) and {c["name"]: c["image"] for c in cs} ==
            {k: image(k, v) for k, v in expected.items()})


def patch_template(url, body):
    # ARM may acknowledge the asynchronous update with no response body.
    subprocess.run(
        [
            "az",
            "rest",
            "--method",
            "patch",
            "--url",
            url,
            "--body",
            json.dumps(body),
            "--only-show-errors",
            "-o",
            "none",
        ],
        capture_output=True,
        check=True,
        timeout=180,
    )


def main():
    env = os.environ
    sub, stage, commit = env["SUBSCRIPTION"], env["STAGE"], env["GITHUB_SHA"]
    require(az("account", "show")["id"] == sub)
    require(Path("receipt/revision").read_text().strip() == commit)
    published = images(Path("receipt/images").read_text().splitlines())["api"]
    inference = stage in CHAT_STAGES
    rid = resource_id(sub, "inference" if inference else "webui")
    url = "https://management.azure.com" + rid
    suffix = "?api-version=" + API

    def read(path=""):
        return az("rest", "--method", "get", "--url", url + path + suffix)

    def verify_revision(rev, digest, rollback_source=False):
        require(
            re.fullmatch(
                r"hhc-ai-api--[a-z0-9-]+" if inference else r"hhc-webui--[a-z0-9-]+",
                rev,
            )
        )
        serving(read("/revisions/" + rev), digest, inference, rollback_source)

    app = read()
    p = app["properties"]
    if p["latestRevisionName"] != p["latestReadyRevisionName"]:
        # Single revision mode can retain the previous revision after a failed update.
        # Never write over a pending rollout. Prove the original still serves.
        check(p, published, inference)
        verify_revision(
            p["latestReadyRevisionName"],
            INFERENCE if inference else BASELINE["account"],
        )
        print("Original revision healthy at 100%, no update applied", flush=True)
        raise ValueError("pending or unsuccessful candidate")
    digest, body, rev, old, new = preview(app, rid, stage, commit, published)
    # Retain the exact active image and traffic checks even when reverting
    # a revision that became unhealthy after it took traffic.
    verify_revision(rev, old, stage in ("chat-rollback", "webui-rollback"))
    print(
        (
            "Inference image with unchanged routes"
            if inference
            else "Account image for shared skills"
        ),
        rev,
        old,
        "->",
        new,
        flush=True,
    )
    print("Preview SHA256", digest, flush=True)
    if not env["REVIEWED"]:
        return
    require(env["REVIEWED"] == digest)
    require(preview(read(), rid, stage, commit, published)[0] == digest)

    def ready():
        current = read()
        p = current["properties"]
        latest = p["latestRevisionName"]
        if (
            latest == rev
            or latest != p["latestReadyRevisionName"]
            or p["provisioningState"] != "Succeeded"
        ):
            return False
        check(p, new, inference)
        require(p["template"] == body["properties"]["template"])
        require(
            current["identity"] == app["identity"]
            and p["configuration"] == app["properties"]["configuration"]
        )
        if p["runningStatus"] != "Running":
            return False
        try:
            verify_revision(latest, new)
        except ValueError:
            return False
        print(
            "Verified private inference" if inference else "Verified private WebUI",
            latest,
            new,
        )
        return True

    try:
        patch_template(url + suffix, body)
        wait(ready)
    except Exception:
        verify_revision(rev, old)
        print("Previous revision healthy at 100%", flush=True)
        raise


if __name__ == "__main__":
    try:
        main()
    except Exception:
        raise SystemExit(
            "Stopped. Check the receipt, preview and revision health."
        ) from None
