"""A fixed, account-only Key Vault projection over the verified SOUL release."""
from copy import deepcopy
import json
import re

from bootstrap import require
import nas_files_release as files
import webui_account as ui

BASE = "c7c16c0a6d1208292d86fbbd4851c6066cfcfe42faf2444981bdcbeface1d523"
DEPLOY, ROLLBACK, CLEANUP = "worker-webui-mcp", "worker-webui-mcp-rollback", "worker-webui-mcp-cleanup"
PERSONAL = ("dispatch-personal-webui", "dispatch-personal-webui-rollback")
NATIVE = ("dispatch-native-inference", "dispatch-native-inference-rollback",
          "dispatch-native-webui", "dispatch-native-webui-rollback")
DISPATCH = {"dispatch-inference": "inference", "dispatch-inference-rollback": "inference",
            "dispatch-webui": "webui", "dispatch-webui-rollback": "webui",
            **{stage: "webui" for stage in PERSONAL},
            **{stage: ("inference" if "-inference" in stage else "webui") for stage in NATIVE}}
STATES = {DEPLOY: ("off", "mounted"), ROLLBACK: ("mounted", "detached"), CLEANUP: ("detached", "off"),
          **{stage: ("mounted", "mounted") for stage in DISPATCH}}
ROLE = "webui-mcp"
IDS = ("clientId", "principalId")
NAMES = {"catalog": "mcp-catalog", "data-key": "mcp-data-key", "database-url": "mcp-database-url",
         "google-client-secret": "mcp-google", "onedrive-client-secret": "mcp-onedrive"}
MOUNT = dict(volumeName="hhc-mcp", mountPath="/run/secrets/hhc-mcp")
VOLUME = dict(name=MOUNT["volumeName"], storageType="Secret", secrets=[
    dict(secretRef=NAMES[key], path=key + ".json" if key == "catalog" else key)
    for key in ("catalog", "google-client-secret", "onedrive-client-secret")])
ENV = [dict(name="HHC_MCP_DATABASE_URL", secretRef=NAMES["database-url"]),
       dict(name="HHC_MCP_DATA_KEY", secretRef=NAMES["data-key"])]


def only_current(revisions, current):
    # Never detach app-level references from an older, still-active revision.
    require(not revisions.get("nextLink"))
    require(all(isinstance(r["properties"].get("active"), bool) for r in revisions["value"]))
    live = [r["name"] for r in revisions["value"] if r["properties"]["active"]]
    require(live == [current])


class Binding:
    def __init__(self, stage, sub, target, raw):
        def unique(pairs):
            require(len(dict(pairs)) == len(pairs))
            return dict(pairs)

        pins = json.loads(raw, object_pairs_hook=unique)
        require(isinstance(pins, dict) and pins.keys() == NAMES.keys() | set(IDS))
        self.role = files.identity(sub, ROLE)
        self.ids = {k: pins.pop(k) for k in IDS}
        require(all(isinstance(v, str) and re.fullmatch("[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}", v)
                    for v in self.ids.values()) and self.ids["clientId"] != self.ids["principalId"])
        require(all(isinstance(v, str) and re.fullmatch("[0-9a-f]{32}", v) for v in pins.values()))
        require(target != BASE)
        self.source, self.destination = STATES[stage]
        self.before = target if self.source == "mounted" else BASE
        self.after = target if self.destination == "mounted" else BASE
        self.refs = [dict(name=name, identity=self.role,
                          keyVaultUrl=files.VAULT + "hhc-webui-mcp-" + key + "/" + pins[key])
                     for key, name in NAMES.items()]

    def verify_role(self, resource):
        require(resource["id"].lower() == self.role.lower())
        require(all(resource.get(k) == v for k, v in self.ids.items()))

    def project(self, app, after):
        """On the verifier's copy remove exactly the expected MCP additions."""
        p = app["properties"]
        state = self.destination if after else self.source
        ids = files.normalized_identity(app["identity"])["userAssignedIdentities"]
        if state != "off":
            actual = ids.pop(self.role.lower(), None)
            require(actual and all(actual.get(k) == v for k, v in self.ids.items()))
            app["identity"]["userAssignedIdentities"] = ids
            self.remove_setting(p["configuration"]["identitySettings"])
        require(all(str(entry.get(k, "")).lower() != v for entry in ids.values()
                    for k, v in self.ids.items()))
        require(not files.index(p["template"]["containers"])["account"].get("command"))
        secrets = p["configuration"]["secrets"]
        if state != "off":
            actual = files.index(secrets)
            for ref in self.refs:
                entry = actual.get(ref["name"])
                require(entry and {**entry, "identity": entry["identity"].lower()} ==
                        {**ref, "identity": ref["identity"].lower()})
                secrets.remove(entry)
        if state == "mounted":
            self.detach(p["template"])
        # Reject reserved env names, duplicate or aliased references, including
        # references outside container env such as rules, registries and probes.
        rest = json.dumps([p["configuration"], p["template"]]).lower()
        require(self.role.lower() not in rest and "hhc_mcp_" not in rest and MOUNT["mountPath"] not in rest
                and all(name not in rest for name in NAMES.values()))

    @staticmethod
    def detach(template):
        account = files.index(template["containers"])["account"]
        for entry in ENV:
            account["env"].remove(entry)
        account["volumeMounts"].remove(MOUNT)
        # Azure may reorder the items returned inside a secret volume.
        volume = files.index(template["volumes"]).get(VOLUME["name"])
        require(volume and {**volume, "secrets": sorted(volume["secrets"], key=lambda v: v["secretRef"])} == VOLUME)
        template["volumes"].remove(volume)

    def remove_setting(self, settings):
        matches = [item for item in settings if item["identity"].lower() == self.role.lower()]
        require(len(matches) == 1 and matches[0] == dict(identity=matches[0]["identity"], lifecycle="None"))
        settings.remove(matches[0])

    def expected_identity(self, before):
        result = deepcopy(before)
        ids = result["userAssignedIdentities"]
        if self.source == "off":
            ids[self.role] = self.ids.copy()
        elif self.destination == "off":
            del ids[next(k for k in ids if k.lower() == self.role.lower())]
        return result

    def patch(self, app):
        require(self.source != self.destination)
        p = app["properties"]
        body = {"properties": self.delta(p)}
        if self.destination == "detached":
            return body  # only the revision changes during rollback
        settings = p["configuration"]["identitySettings"]
        if self.destination == "mounted":
            settings.append(dict(identity=self.role, lifecycle="None"))
        else:
            self.remove_setting(settings)
        body["properties"]["configuration"]["identitySettings"] = settings
        # ARM accepts empty objects to preserve assignments and null for removal.
        ids = {k: {} for k in app["identity"]["userAssignedIdentities"]}
        if self.destination == "off":
            ids[next(k for k in ids if k.lower() == self.role.lower())] = None
        else:
            ids[self.role] = {}
        body["identity"] = dict(type="UserAssigned", userAssignedIdentities=ids)
        app["identity"] = self.expected_identity(app["identity"])
        return body

    def delta(self, p):
        secrets = p["configuration"]["secrets"]
        if self.destination == "off":
            actual = files.index(secrets)
            for ref in self.refs:
                secrets.remove(actual[ref["name"]])
            return {"configuration": {"secrets": secrets}}
        template = p["template"]
        account = files.index(template["containers"])["account"]
        account["image"] = ui.image("account", self.after)
        if self.destination == "mounted":
            secrets.extend(deepcopy(self.refs))
            template["volumes"].append(deepcopy(VOLUME))
            account["volumeMounts"].append(MOUNT.copy())
            account["env"].extend(deepcopy(ENV))
            return {"template": template, "configuration": {"secrets": secrets}}
        self.detach(template)
        return {"template": template}
