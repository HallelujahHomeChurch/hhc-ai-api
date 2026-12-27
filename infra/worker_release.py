"""WebUI-only delta over the verified, deployed usage release."""
from copy import deepcopy
import json
import re

from bootstrap import require
import nas_files_release as files
import webui_account as ui

DEPLOY, ROLLBACK, CLEANUP = "worker-webui", "worker-webui-rollback", "worker-webui-cleanup"
REFRESH, REVERT = "worker-webui-history", "worker-webui-history-rollback"
TEMPORARY = "USER_PERMISSIONS_CHAT_TEMPORARY_ENFORCED"
BOUND_IMAGE = "2f382886161db4f3a3f90e3e70030b71f3bd13e4948c425accc28e4e2c146cb3"
STATES = {DEPLOY: ("off", "bound"), ROLLBACK: ("bound", "detached"), CLEANUP: ("detached", "off"),
          REFRESH: ("bound", "bound"), REVERT: ("bound", "bound")}
ENV = {"name": "HHC_WORKER_TOKEN", "secretRef": "worker-token"}


class Transition:
    def __init__(self, stage, sub, target, raw):
        def unique(pairs):
            require(len(dict(pairs)) == len(pairs))
            return dict(pairs)

        cfg = json.loads(raw, object_pairs_hook=unique)
        require(set(cfg) == {"usageDigest", "version"})
        require(re.fullmatch("[0-9a-f]{64}", cfg["usageDigest"]) and cfg["usageDigest"] != target)
        require(re.fullmatch("[0-9a-f]{32}", cfg["version"]))
        self.stage = stage
        self.source, self.destination = STATES[stage]
        self.api = target
        self.usage = cfg["usageDigest"]
        self.before = target if self.source == "bound" else self.usage
        self.after = target if self.destination == "bound" else self.usage
        if stage in (REFRESH, REVERT):
            require(target != BOUND_IMAGE)
            self.api = BOUND_IMAGE
            if stage == REFRESH:
                self.before = BOUND_IMAGE
            else:
                self.after = BOUND_IMAGE
        self.secret = dict(name=ENV["secretRef"], identity=files.identity(sub, "caller-webui"),
                           keyVaultUrl=files.VAULT + "hhc-webui-worker-token/" + cfg["version"])

    def project(self, app, after):
        """Strip only the expected delta before the full P1 checks."""
        state = self.destination if after else self.source
        projected = deepcopy(app)
        p = projected["properties"]
        if self.stage in (REFRESH, REVERT):
            chat = files.index(p["template"]["containers"])["chat"]
            env = files.index(chat["env"])
            enabled = after == (self.stage == REFRESH)
            for key in ("USER_PERMISSIONS_CHAT_SHARE", "ENABLE_ADMIN_CHAT_ACCESS",
                        "ENABLE_MEMORIES", "ENABLE_TOOLS", "ENABLE_TOOL_SERVERS", "ENABLE_PERSISTENT_CONFIG"):
                require(env.get(key) == dict(name=key, value="false"))
            require(env.get(TEMPORARY) == dict(name=TEMPORARY, value="false" if enabled else "true"))
        if state != "off":
            secrets = p["configuration"]["secrets"]
            entry = files.index(secrets).get(self.secret["name"])
            require(entry is not None)
            require({**entry, "identity": entry["identity"].lower()} ==
                    {**self.secret, "identity": self.secret["identity"].lower()})
            secrets.remove(entry)
        if state == "bound":
            files.index(p["template"]["containers"])["account"]["env"].remove(ENV)
        # Reject duplicate env names, aliases in other containers, scale-rule
        # references and any latent use of the reserved secret.
        for c in p["template"]["containers"]:
            require(ENV["name"] not in files.index(c.get("env") or []))
        require(ENV["secretRef"] not in json.dumps(p["template"]))
        return projected

    def delta(self, app):
        p = app["properties"]
        secrets = p["configuration"]["secrets"]
        if self.destination == "off":
            secrets.remove(files.index(secrets)[self.secret["name"]])
            return {"configuration": {"secrets": secrets}}
        account = files.index(p["template"]["containers"])["account"]
        account["image"] = ui.image("account", self.after)
        change = {"template": p["template"]}
        if self.stage in (REFRESH, REVERT):
            chat = files.index(p["template"]["containers"])["chat"]
            files.index(chat["env"])[TEMPORARY]["value"] = "false" if self.stage == REFRESH else "true"
            return change
        if self.destination == "bound":
            account["env"].append(ENV.copy())
            secrets.append(self.secret.copy())
            change["configuration"] = {"secrets": secrets}
        else:
            account["env"].remove(ENV)
        return change
