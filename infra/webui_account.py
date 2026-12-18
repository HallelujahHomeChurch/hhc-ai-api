"""Replace only the admission image on the existing private WebUI revision."""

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
    "account": "548c7bcc5a4e72eb1656349b9bc2ad392ae14effe41fd6da99a8276ac0114f75",
    "chat": "e7b26cf32ea8da300350b606927c69861aa91177a99bea4541ef02238370e220",
    "document-worker": "4214b622dfa745e258514c4cee3e1bd355f4e929573c22a9c7a3aaf043b82e1d",
}
KINDS = {"account": "api", "chat": "webui", "document-worker": "documents"}


def image(name, digest):
    require(re.fullmatch("[0-9a-f]{64}", digest))
    return f"alive.azurecr.io/hhc-ai-{KINDS[name]}@sha256:{digest}"


def check(p, current):
    config = p["configuration"]
    ingress = config["ingress"]
    require(
        config["activeRevisionsMode"] == "Single"
        and ingress["external"] is False
        and ingress["allowInsecure"] is False
        and ingress["targetPort"] == 8081
        and ingress["traffic"] == [{"latestRevision": True, "weight": 100}]
    )
    template = p["template"]
    require(not template.get("revisionSuffix") and not template.get("initContainers"))
    require(template["scale"]["minReplicas"] == template["scale"]["maxReplicas"] == 1)
    containers = template["containers"]
    require(len(containers) == 3)
    require(
        {c["name"]: c["image"] for c in containers}
        == {k: image(k, v) for k, v in dict(BASELINE, account=current).items()}
    )
    (account,) = [c for c in containers if c["name"] == "account"]
    require(account["args"] == ["webui-auth"])
    return account


def preview(app, rid, stage, commit, published):
    require(stage in ("webui-account", "webui-rollback"))
    require(app["id"].lower() == rid.lower())
    old, new = BASELINE["account"], published
    require(old != new)
    if stage == "webui-rollback":
        old, new = new, old
    p = deepcopy(app["properties"])
    rev = p["latestReadyRevisionName"]
    require(re.fullmatch(r"hhc-webui--[a-z0-9-]+", rev))
    require(
        p["provisioningState"] == "Succeeded"
        and p["runningStatus"] == "Running"
        and p["latestRevisionName"] == rev
    )
    account = check(p, old)
    account["image"] = image("account", new)
    body = {"properties": {"template": p["template"]}}
    data = [rid, stage, commit, rev, old, body, p["configuration"], app["identity"]]
    digest = hashlib.sha256(
        json.dumps(data, sort_keys=True, separators=(",", ":")).encode()
    ).hexdigest()
    return digest, body, rev, old, new


def serving(revision, digest):
    p = revision["properties"]
    require(
        p["healthState"] == "Healthy"
        and p["active"] is True
        and p["trafficWeight"] == 100
    )
    cs = p["template"]["containers"]
    require(
        len(cs) == 3
        and {c["name"]: c["image"] for c in cs}
        == {k: image(k, v) for k, v in dict(BASELINE, account=digest).items()}
    )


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
    rid = resource_id(sub, "webui")
    url = "https://management.azure.com" + rid
    suffix = "?api-version=" + API

    def read(path=""):
        return az("rest", "--method", "get", "--url", url + path + suffix)

    def verify_revision(rev, digest):
        require(re.fullmatch(r"hhc-webui--[a-z0-9-]+", rev))
        serving(read("/revisions/" + rev), digest)

    app = read()
    p = app["properties"]
    if p["latestRevisionName"] != p["latestReadyRevisionName"]:
        # Single revision mode can retain the previous revision after a failed update.
        # Never write over a pending rollout. Prove the original still serves.
        check(p, published)
        verify_revision(p["latestReadyRevisionName"], BASELINE["account"])
        print("Original revision healthy at 100%, no update applied", flush=True)
        raise ValueError("pending or unsuccessful candidate")
    digest, body, rev, old, new = preview(app, rid, stage, commit, published)
    verify_revision(rev, old)
    print("Account image only", rev, old, "->", new, flush=True)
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
        check(p, new)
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
        print("Verified private WebUI", latest, new)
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
