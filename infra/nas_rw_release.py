"""Exact configuration overlay for the disabled-by-default NAS writer pilot."""
from copy import deepcopy
import hashlib
import ipaddress
import re

from bootstrap import require
import mcp_release as mcp
import nas_files_release as files

DEPLOY, ROLLBACK, CLEANUP = (
    "native-official-nas-rw", "native-official-nas-rw-rollback", "native-official-nas-rw-cleanup",
)
STAGES = (DEPLOY, ROLLBACK, CLEANUP)
ROLE = "nas-rw"
VAULT = "https://hhc-ai-nas-kv.vault.azure.net/secrets/"
SLOTS = ("password", "server-ca", "client-cert", "client-key", "database-url", "data-key")
NAMES = {"nas-rw-" + slot for slot in SLOTS}
PILOT_SCOPE_HASH = "acc1b46cc2e0ea107243b1f0b86fcecf7ac978bd6bdd57f19eea68d2081ae477"
ENV_NAMES = {"NAS_SERVICE_RW_ENABLED", "NAS_SERVICE_RW_SCOPE", "NAS_SERVICE_RW_RELAY_IP",
             "HHC_NAS_RW_DATABASE_URL", "HHC_NAS_RW_DATA_KEY"}
MOUNT = dict(volumeName="nas-rw", mountPath="/run/secrets/nas-rw")
VOLUME = dict(name="nas-rw", storageType="Secret", secrets=[
    dict(secretRef="nas-rw-" + slot, path=filename) for slot, filename in (
        ("password", "password"), ("server-ca", "server-ca.pem"),
        ("client-cert", "client.pem"), ("client-key", "client.key"))])


def parse(raw):
    value = mcp.pin_json(raw)
    require(value.keys() == {"clientId", "principalId", "scope", "relay", "versions"})
    for key in mcp.IDS:
        require(isinstance(value[key], str) and re.fullmatch("[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}", value[key]))
    require(isinstance(value["scope"], str) and hashlib.sha256(value["scope"].encode()).hexdigest() == PILOT_SCOPE_HASH)
    ip = ipaddress.IPv4Address(value["relay"])
    require(any(ip in ipaddress.ip_network(c) for c in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))
    require(isinstance(value["versions"], dict) and value["versions"].keys() == set(SLOTS))
    require(all(isinstance(v, str) and re.fullmatch("[0-9a-f]{32}", v) for v in value["versions"].values()))
    return value


def binding(sub, raw):
    return Binding(sub, parse(raw)) if raw else Binding(sub, None)


class Binding:
    def __init__(self, sub, pins):
        self.role = files.identity(sub, ROLE)
        self.pins = pins
        self.refs = [dict(name="nas-rw-"+slot, identity=self.role,
                          keyVaultUrl=VAULT+"hhc-nas-rw-"+slot+"/"+pins["versions"][slot])
                     for slot in SLOTS] if pins else []
        self.setting = dict(identity=self.role, lifecycle="None")
        self.env = [dict(name="NAS_SERVICE_RW_ENABLED", value="true"),
                    dict(name="NAS_SERVICE_RW_SCOPE", value=pins["scope"]),
                    dict(name="NAS_SERVICE_RW_RELAY_IP", value=pins["relay"]),
                    dict(name="HHC_NAS_RW_DATABASE_URL", secretRef="nas-rw-database-url"),
                    dict(name="HHC_NAS_RW_DATA_KEY", secretRef="nas-rw-data-key")] if pins else []

    def strip(self, app):
        """Verify the exact overlay before returning the existing official baseline."""
        p = app["properties"]
        template, cfg = p["template"], p["configuration"]
        role = self.role.lower()
        ids = app["identity"]["userAssignedIdentities"]
        normalized = files.normalized_identity(app["identity"])["userAssignedIdentities"]
        has_identity = role in normalized
        settings = [s for s in cfg.get("identitySettings", []) or [] if s["identity"].lower() == role]
        refs = [s for s in cfg["secrets"] if s["name"] in NAMES]
        for ref in cfg["secrets"]:
            if ref["name"] not in NAMES:
                require(ref["identity"].lower() != role and not ref.get("keyVaultUrl", "").lower().startswith(VAULT+"hhc-nas-rw-"))
        require(all(reg["identity"].lower() != role for reg in cfg["registries"]))
        volumes = [v for v in template.get("volumes", []) or [] if v["name"] == VOLUME["name"]]
        for volume in template.get("volumes", []) or []:
            if volume["name"] != VOLUME["name"]:
                require(not any(s["secretRef"] in NAMES for s in volume.get("secrets", [])))
        account = files.index(template["containers"])["account"]
        mounts = []
        env = []
        for c in template["containers"]:
            observed = [s for s in c.get("volumeMounts", []) or []
                        if s.get("volumeName") == MOUNT["volumeName"] or s.get("mountPath") == MOUNT["mountPath"]]
            entries = [e for e in c.get("env", []) if e["name"] in ENV_NAMES or e.get("secretRef") in NAMES or
                       e["name"].startswith(("NAS_SERVICE_RW_", "HHC_NAS_RW_"))]
            if c is account:
                mounts, env = observed, entries
            else:
                require(not observed and not entries)
        if not has_identity:
            require(not settings and not refs and not volumes and not mounts and not env)
            return "off"
        require(self.pins and app["identity"]["type"] == "UserAssigned")
        require(normalized[role] == {k: self.pins[k] for k in mcp.IDS})
        require([{**s, "identity": s["identity"].lower()} for s in settings] == [{**self.setting, "identity": role}])
        require(files.index([{**s, "identity": s["identity"].lower()} for s in refs]) ==
                files.index([{**s, "identity": role} for s in self.refs]))
        active = bool(volumes or mounts or env)
        if active:
            require(volumes == [VOLUME] and mounts == [MOUNT] and files.index(env) == files.index(self.env))
            account["volumeMounts"].remove(mounts[0])
            template["volumes"].remove(volumes[0])
            for entry in env:
                account["env"].remove(entry)
        cfg["secrets"] = [s for s in cfg["secrets"] if s not in refs]
        cfg["identitySettings"] = [s for s in cfg["identitySettings"] if s not in settings]
        del ids[next(k for k in ids if k.lower() == role)]
        return "active" if active else "detached"

    def state(self, app):
        return self.strip(deepcopy(app))

    def patch(self, app, stage):
        require(self.pins and stage in STAGES)
        state = self.state(app)
        require((stage == DEPLOY and state in ("off", "detached")) or
                (stage == ROLLBACK and state == "active") or (stage == CLEANUP and state == "detached"))
        p = app["properties"]
        template, cfg = p["template"], p["configuration"]
        account = files.index(template["containers"])["account"]
        delta = {}
        body = {"properties": delta}
        if stage == DEPLOY:
            account["env"].extend(deepcopy(self.env))
            account.setdefault("volumeMounts", []).append(deepcopy(MOUNT))
            template.setdefault("volumes", []).append(deepcopy(VOLUME))
            delta["template"] = template
        elif stage == ROLLBACK:
            account["env"] = [e for e in account["env"] if e["name"] not in ENV_NAMES]
            account["volumeMounts"].remove(MOUNT)
            template["volumes"].remove(VOLUME)
            delta["template"] = template
        if (stage == DEPLOY and state == "off") or stage == CLEANUP:
            ids = app["identity"]["userAssignedIdentities"]
            if stage == DEPLOY:
                ids[self.role] = {k: self.pins[k] for k in mcp.IDS}
                cfg["secrets"].extend(deepcopy(self.refs))
                cfg.setdefault("identitySettings", []).append(deepcopy(self.setting))
                role_value = self.role
            else:
                role_value = next(k for k in ids if k.lower() == self.role.lower())
                del ids[role_value]
                cfg["secrets"] = [s for s in cfg["secrets"] if s["name"] not in NAMES]
                cfg["identitySettings"] = [s for s in cfg["identitySettings"] if s["identity"].lower() != self.role.lower()]
            body["identity"] = dict(type="UserAssigned", userAssignedIdentities={
                **{k: {} for k in ids}, role_value: {} if stage == DEPLOY else None})
            delta["configuration"] = {key: cfg[key] for key in ("secrets", "identitySettings")}
        expected = {DEPLOY:"active", ROLLBACK:"detached", CLEANUP:"off"}[stage]
        require(self.state(app) == expected)
        return body
