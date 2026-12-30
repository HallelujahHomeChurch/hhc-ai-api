"""Reviewed rollout of the official runtime. No credentials or database access."""
from copy import deepcopy
import hashlib
import json
import os
from pathlib import Path
import re

import bootstrap as b
from bootstrap import require
import mcp_release as mcp
import nas_files_release as files
import print_binding as printing
import nas_service_release as nas
import nas_rw_release as nas_rw
import usage_release as usage
import webui_account as ui
import worker_release as worker

API = worker.VISION_IMAGE
ACCOUNT = "4316a4eccd8376a8b4826079ca2239bccb46cfb06af70d4df66d5936e2bc0add"
CHAT = "f56efc1c97efe70012cb9a80bec1cd2018a2f02bf0c1a83046eb05b5db0dc823"
ORIGIN = "https://ai.alive.org.tw"
HOST = "hhc-ai-api.internal.gentleriver-81abd7bc.eastasia.azurecontainerapps.io"
ENDPOINT = "https://" + HOST + "/priv/v1/webui-native"
PRIVATE = "https://alive-account-private-kv.vault.azure.net/secrets/"
ADMISSION = "account-webui-private-token"
SECRETS = {
    "native-identity": files.VAULT + "hhc-ai-webui-native-identity-key",
    "native-embedding": files.VAULT + "hhc-ai-webui-native-token",
    ADMISSION: PRIVATE + ADMISSION,
    "native-oidc-client": files.VAULT + "hhc-webui-native-client-secret",
    "native-scim": PRIVATE + "account-webui-scim-token",
}
# Each tuple records the exact source and destination state of both apps.
OLD, BRIDGE, NATIVE = (False, False), (True, False), (True, True)
STAGES = {
    "native-official-inference": ("inference", OLD, BRIDGE),
    "native-official-webui": ("webui", BRIDGE, NATIVE),
    "native-official-webui-rollback": ("webui", NATIVE, BRIDGE),
    "native-official-inference-rollback": ("inference", BRIDGE, OLD),
}
PRINT_MIGRATE = "native-official-print-worker-migrate"
PRINT_INFERENCE = "native-official-print-worker-inference"
PRINT_IMAGES = ("native-official-print-worker", "native-official-print-worker-rollback")
PRINT_ENABLE = ("native-official-print-worker-enable", "native-official-print-worker-enable-rollback")
PRINT_PROFILE = "HHC_WORKER_PRINT_PROFILE"
# Verified worker contract from publications 52571118496 and 52685450037.
PRINT_INTEGRATED_PAIR = (
    "6425e70bde5d1f1dd0a9ac9f804a192b414dc934e5d4a8f3ac99083c02ebe70d",
    "ed3a8be2aa58c4650bf974f20e9e90ee72ea9557b7ab0a34a9f28f2d99ca1ed9",
)
PRINT_UPDATES = ("native-official-print-preview", "native-official-print-preview-rollback")
PRINT_ENV = dict(name="WEBUI_MCP_PRINT_PREVIEW", value="true")
ACCOUNT_UPDATES = ("native-official-account", "native-official-account-rollback")
DOCUMENT_UPDATES = ("native-official-documents", "native-official-documents-rollback")
RESOURCE_UPDATES = ("native-official-resources", "native-official-resources-rollback")
CHAT_RESOURCES = {"cpu": 1.5, "memory": "3Gi", "ephemeralStorage": "8Gi"}
ACCOUNT_RESOURCES = {"cpu": 0.25, "memory": "0.5Gi", "ephemeralStorage": "1Gi"}
DOCUMENT_RESOURCES = {"cpu": 0.5, "memory": "1Gi", "ephemeralStorage": "2Gi"}
INFERENCE_REFRESH = ("native-official-inference-refresh", "native-official-inference-refresh-rollback")
CHAT_REFRESH = ("native-official-chat-refresh", "native-official-chat-refresh-rollback")
MCP_UPDATES = dict(zip((
    "native-official-mcp-config", "native-official-mcp-config-cleanup",
    "native-official-mcp-config-rollback", "native-official-mcp-config-rollback-cleanup",
), mcp.CONFIG_STAGES))
SKILL_SHARING_UPDATES = ("native-official-skill-sharing", "native-official-skill-sharing-rollback")
SKILL_SHARING_ENV = {
    name: dict(name=name, value="true") for name in (
        "USER_PERMISSIONS_WORKSPACE_SKILLS_ALLOW_SHARING",
        "USER_PERMISSIONS_WORKSPACE_SKILLS_ALLOW_PUBLIC_SHARING",
    )
}
BACKGROUND_TASK_UPDATES = ("native-official-background-tasks", "native-official-background-tasks-rollback")
BACKGROUND_TASK_NAMES = (
    "ENABLE_MEMORY_BACKGROUND_REVIEW", "ENABLE_TITLE_GENERATION", "ENABLE_TAGS_GENERATION",
    "ENABLE_FOLLOW_UP_GENERATION", "USER_PERMISSIONS_CHAT_MULTIPLE_MODELS",
)
ATTACHMENT_CAPACITY_UPDATES = ("native-official-attachment-capacity", "native-official-attachment-capacity-rollback")
ATTACHMENT_CAPACITY_BASE = {"FILE_MAX_SIZE": "7", "FILE_MAX_COUNT": "4"}
ATTACHMENT_CAPACITY_RAISED = {"FILE_MAX_SIZE": "25", "FILE_MAX_COUNT": "10"}
IMAGE_INFERENCE_UPDATES = ("native-official-image-inference", "native-official-image-inference-rollback")
IMAGE_WEBUI_UPDATES = ("native-official-image-webui", "native-official-image-webui-rollback")
IMAGE_INFERENCE_ENV = dict(name="AI_WEBUI_NATIVE_IMAGES", value="true")
IMAGE_WEBUI_BASE = {"ENABLE_IMAGE_GENERATION": dict(name="ENABLE_IMAGE_GENERATION", value="false")}
IMAGE_WEBUI_PROFILE = {
    key: dict(name=key, value=value) for key, value in {
        "ENABLE_IMAGE_GENERATION": "true",
        "USER_PERMISSIONS_FEATURES_IMAGE_GENERATION": "true",
        "IMAGE_GENERATION_ENGINE": "openai",
        "IMAGE_GENERATION_MODEL": "gpt-image-2.6-flare",
        "IMAGE_SIZE": "1024x1024",
        "IMAGES_OPENAI_API_BASE_URL": ENDPOINT,
        "IMAGES_OPENAI_PARAMS": '{"quality":"low"}',
        "ENABLE_IMAGE_EDIT": "false",
    }.items()
}
IMAGE_WEBUI_PROFILE["IMAGES_OPENAI_API_KEY"] = dict(name="IMAGES_OPENAI_API_KEY", secretRef="native-embedding")
PERSONAL_PRODUCTIVITY_UPDATES = ("native-official-personal-productivity", "native-official-personal-productivity-rollback")
PERSONAL_PRODUCTIVITY_TOOLS = ("notes", "canvas", "calendar", "artifacts", "todos", "tasks")
PERSONAL_PRODUCTIVITY_ENV = dict(name="ENABLE_TASKS", value="true")
WEEKLY_UPDATES = ("native-official-weekly", "native-official-weekly-rollback")
WEEKLY_ENV_NAMES = ("HHC_WEEKLY_READ_ENABLED", "HHC_WEEKLY_NAS_PATH")
OFFICIAL_UPDATES = (PRINT_MIGRATE, PRINT_INFERENCE, *PRINT_IMAGES, *PRINT_ENABLE, *ACCOUNT_UPDATES, *DOCUMENT_UPDATES, *RESOURCE_UPDATES, *INFERENCE_REFRESH, *CHAT_REFRESH, *PRINT_UPDATES, *printing.STATES, *MCP_UPDATES, *SKILL_SHARING_UPDATES,
                    *BACKGROUND_TASK_UPDATES, *ATTACHMENT_CAPACITY_UPDATES,
                    *IMAGE_INFERENCE_UPDATES, *IMAGE_WEBUI_UPDATES, *PERSONAL_PRODUCTIVITY_UPDATES, *WEEKLY_UPDATES, *nas_rw.STAGES)
ROLES = {"inference": "runtime", "webui": "caller-webui"}
ALIASES = ["hhc-chat", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"]
CALLER_ENV = {"AI_WEBUI_NATIVE_JWT_SECRET": "native-identity", "AI_WEBUI_ACCOUNT_ADMISSION_TOKEN": ADMISSION}
SECRET_ENV = {
    "inference": {**CALLER_ENV, "AI_WEBUI_NATIVE_TOKEN": "native-embedding"},
    "account": CALLER_ENV,
    "chat": {
        "FORWARD_USER_INFO_HEADER_JWT_SECRET": "native-identity",
        "OAUTH_CLIENT_SECRET": "native-oidc-client",
        "EMBEDDING_OPENAI_API_KEY": "native-embedding",
        "SCIM_TOKEN": "native-scim",
    },
}
# Keep each replaced setting in its original slot so a rollback is exact.
COMPACT = worker.compact
MCP = worker.NATIVE_INTEGRATED_ENV["TOOL_SERVER_CONNECTIONS"]
AUTH = {
    "PORT": "8080",
    "CORS_ALLOW_ORIGIN": ORIGIN,
    "OAUTH_CLIENT_ID": "hhc-webui-native",
    "OPENID_PROVIDER_URL": "https://account.alive.org.tw/.well-known/openid-configuration",
    "OPENID_REDIRECT_URI": ORIGIN + "/oauth/oidc/login/callback",
    "OAUTH_TOKEN_ENDPOINT_AUTH_METHOD": "client_secret_basic",
    "OAUTH_CODE_CHALLENGE_METHOD": "S256",
    "OAUTH_SCOPES": "openid profile email offline_access",
    "ENABLE_OAUTH_SIGNUP": "true",
    "OAUTH_AUTO_REDIRECT": "true",
    "OAUTH_EMAIL_CLAIM": "hhc_webui_email",
    "OAUTH_MERGE_ACCOUNTS_BY_EMAIL": "false",
    "OAUTH_UPDATE_EMAIL_ON_LOGIN": "false",
    "OAUTH_UPDATE_NAME_ON_LOGIN": "true",
    "ENABLE_OAUTH_ROLE_MANAGEMENT": "true",
    "OAUTH_ALLOWED_ROLES": "admin,user",
    # Non-matching sentinel: an omitted/empty ACA variable could restore 'admin'.
    "OAUTH_ADMIN_ROLES": "__no_local_admin__",
    "BYPASS_ADMIN_ACCESS_CONTROL": "false",
    "ENABLE_OAUTH_PERSISTENT_CONFIG": "false",
    "ENABLE_OAUTH_ID_TOKEN_COOKIE": "false",
    "ENABLE_SCIM": "true",
    "SCIM_AUTH_PROVIDER": "oidc",
    "WEBUI_AUTH_COOKIE_SAME_SITE": "lax",
    "WEBUI_SESSION_COOKIE_SAME_SITE": "lax",
    "FORWARD_USER_INFO_HEADER_JWT_EXPIRES_SECONDS": "60",
    "USER_PERMISSIONS_FEATURES_AUTOMATIONS": "true",
    "USER_PERMISSIONS_AUTOMATIONS_ALLOW_SHARING": "false",
    "ENABLE_AUTOMATION_WEBHOOKS": "false",
}
REQUIRED = {
    "WEBUI_URL": ORIGIN, "HOST": "127.0.0.1", "WEBUI_AUTH": "true",
    "WEBUI_AUTH_COOKIE_SECURE": "true", "WEBUI_SESSION_COOKIE_SECURE": "true",
    "ENABLE_LOGIN_FORM": "false", "ENABLE_SIGNUP": "false", "ENABLE_INITIAL_ADMIN_SIGNUP": "false",
    "ENABLE_API_KEYS": "false", "DEFAULT_USER_ROLE": "pending", "ENABLE_ADMIN_CHAT_ACCESS": "false",
    "ENABLE_FUNCTIONS": "false", "ENABLE_TOOLS": "false", "ENABLE_CODE_EXECUTION": "false",
    "USER_PERMISSIONS_CHAT_SHARE": "false", "ENABLE_FORWARD_USER_INFO_HEADERS": "true",
    "JWT_EXPIRES_IN": "15m",
}
OLD_VALUES = {
    "WEBUI_AUTH_TRUSTED_EMAIL_HEADER": "X-Staff-Email",
    "WEBUI_AUTH_TRUSTED_ROLE_HEADER": "X-Staff-Role",
    "OPENAI_API_KEYS": "local-only",
    "OPENAI_API_BASE_URLS": "http://127.0.0.1:8082",
    "EMBEDDING_OPENAI_API_BASE_URL": "http://127.0.0.1:8082",
    "EMBEDDING_OPENAI_API_KEY": "local-only",
    "ENABLE_PASSWORD_AUTH": "true", "ENABLE_WEBSOCKET_SUPPORT": "false",
    "TOOL_SERVER_CONNECTIONS": MCP, "ENABLE_AUTOMATIONS": "false",
}
NEW_VALUES = {
    "ENABLE_PASSWORD_AUTH": "false", "ENABLE_WEBSOCKET_SUPPORT": "true",
    "OPENAI_API_CONFIGS": COMPACT({"0": {"auth_type": "system_oauth", "model_ids": ALIASES}}),
    "OPENAI_API_BASE_URLS": ENDPOINT, "EMBEDDING_OPENAI_API_BASE_URL": ENDPOINT,
    "TOOL_SERVER_CONNECTIONS": COMPACT([dict(json.loads(MCP)[0], auth_type="system_oauth")]),
    "WEBUI_NAME": "助理｜哈利路亞家教會",
    "ENABLE_AUTOMATIONS": "true", **AUTH,
}


def settings(name, enabled):
    values = {}
    if name == "chat":
        values = dict(NEW_VALUES if enabled else OLD_VALUES)
        metadata = json.loads(worker.browser_python_settings()[1]["DEFAULT_MODEL_METADATA"])
        metadata["builtinTools"].update(subagents=True, automations=enabled)
        values["DEFAULT_MODEL_METADATA"] = COMPACT(metadata)
    elif name == "account" and enabled:
        values["WEBUI_MCP_NATIVE_OIDC"] = "true"
    entries = [dict(name=k, value=v) for k, v in values.items()]
    if name == "account" and not enabled:
        entries.append(dict(name="ACCOUNT_CLIENT_SECRET", secretRef="oidc"))
    if enabled:
        entries.extend(dict(name=k, secretRef=v) for k, v in SECRET_ENV.get(name, {}).items())
    return files.index(entries)


def image_model_metadata(enabled, productivity=False):
    baseline = json.loads(settings("chat", True)["DEFAULT_MODEL_METADATA"]["value"])
    if enabled:
        baseline["capabilities"]["image_generation"] = True
        baseline["builtinTools"]["image_generation"] = True
    if productivity:
        baseline["builtinTools"].update(dict.fromkeys(PERSONAL_PRODUCTIVITY_TOOLS, True))
    return COMPACT(baseline)


def weekly_settings(path):
    if not path:
        return {}
    parts = path.split("/")
    require(len(path.encode("utf-8")) <= 4096 and len(parts) >= 4 and parts[:2] == ["", "文字事工"]
            and parts[-1] == "published.json" and not any(c in path for c in ",*?\\%")
            and all(c.isprintable() for c in path))
    for part in parts[1:]:
        require(part and part.strip() == part and not part.endswith(".") and part[0] not in "#@.$"
                and part.lower() not in ("home", "homes", "docker", "system", "系統")
                and not any(marker in part.lower() for marker in ("備份", "backup", "back-up", "back_up", "snapshot")))
    return {key: dict(name=key, value=value) for key, value in zip(WEEKLY_ENV_NAMES, ("true", path))}


def legacy_document(digest):
    return {"name": "document-worker", "image": ui.image("document-worker", digest),
            "resources": deepcopy(DOCUMENT_RESOURCES)}


def baseline_document_image(template, digest, integrated=False, compact=False):
    containers = files.index(template["containers"])
    if integrated:
        target = ACCOUNT_RESOURCES if compact else DOCUMENT_RESOURCES
        require(set(containers) == {"account", "chat"} and containers["account"]["resources"] == target)
        if compact:
            require(containers["chat"]["resources"] == ACCOUNT_RESOURCES)
            containers["chat"]["resources"] = deepcopy(CHAT_RESOURCES)
        containers["account"]["resources"] = deepcopy(ACCOUNT_RESOURCES)
        template["containers"].append(legacy_document(digest))
    document = files.index(template["containers"])["document-worker"]
    require(document["image"] == ui.image("document-worker", digest))
    document["image"] = ui.image("document-worker", ui.BASELINE["document-worker"])


def overlay(container, enabled, dest):
    name = container["name"]
    before, after = settings(name, enabled), settings(name, dest)
    keys = settings(name, False).keys() | settings(name, True).keys()
    env = container.get("env") or []
    actual = files.index(env)
    require({k: v for k, v in actual.items() if k in keys} == before)
    for key, item in actual.items():
        if item.get("secretRef") in SECRETS.keys() | {"oidc"} or key in {k for mapping in SECRET_ENV.values() for k in mapping}:
            require(key in before and item == before[key])
        if key in {"WEBUI_MCP_NATIVE_OIDC", "ACCOUNT_CLIENT_SECRET"}:
            require(name == "account" and key in before)
        if name == "chat" and key.startswith(("WEBUI_AUTH_TRUSTED_", "OAUTH_", "OPENID_", "SCIM_",
                                              "FORWARD_USER_INFO_", "OPENAI_", "EMBEDDING_OPENAI_", "BROWSER_SESSION_",
                                              "ENABLE_OAUTH_", "ENABLE_SCIM", "WEBUI_AUTH_TRUSTED")):
            require(key in before)
    if name == "chat":
        for key, value in REQUIRED.items():
            require(actual.get(key) == dict(name=key, value=value))
        for key, secret in {"DATABASE_URL": "database", "WEBUI_SECRET_KEY": "session"}.items():
            require(actual[key] == dict(name=key, secretRef=secret))
    if enabled == dest:
        return
    removed = [key for key in before if key not in after]
    added = [key for key in after if key not in before]
    replacements = dict(zip(removed, added))
    result = []
    for item in env:
        key = item["name"]
        if key in removed:
            if key in replacements:
                result.append(after[replacements[key]])
        else:
            result.append(after.get(key, item))
    result.extend(after[key] for key in added[len(removed):])
    if before or after:
        container["env"] = result


def snapshot(app):
    p = app["properties"]
    return [app["id"].lower(), files.normalized_identity(app["identity"]),
            p["latestReadyRevisionName"], files.normalized_config(p["configuration"]),
            files.normalize(p["template"])]


class Release:
    def __init__(self, env, images):
        self.stage, self.sha, self.sub = env["STAGE"], env["GITHUB_SHA"], env["SUBSCRIPTION"]
        self.kind, self.source, self.destination = STAGES[self.stage]
        self.rollback = self.stage.endswith("-rollback")
        require(not env.get("MIGRATION_EXECUTION") and re.fullmatch("[0-9a-f]{40}", self.sha))
        self.images = images
        require(len({API, ACCOUNT, CHAT, images["api"], images["webui"]}) == 5)
        self.pins = mcp.pin_json(env["NATIVE_OFFICIAL_PINS"])
        require(self.pins.keys() == SECRETS.keys() and len(set(self.pins.values())) == len(SECRETS) and all(
            isinstance(v, str) and re.fullmatch("[0-9a-f]{32}", v) for v in self.pins.values()))
        self.change = worker.Transition(
            mcp.SUBAGENT_UI[0], self.sub, ACCOUNT, env["WORKER_BINDING"], env["MCP_VERSION_PINS"],
            native_base=env["NATIVE_BASE"], runtime_target=CHAT, runtime_base=worker.PYTHON_CHAT_BASE)
        require(self.change.usage == usage.USAGE and self.change.api == API)
        self.bindings = files.binding(env["NAS_BINDING"]), dict(nas.binding(env["NAS_RO_BINDING"]), guide=env["NAS_GUIDE"])

    def refs(self, kind):
        names = set(SECRET_ENV["inference"].values()) if kind == "inference" else set(SECRETS)
        return [dict(name=k, identity=files.identity(self.sub, ROLES[kind]),
                     keyVaultUrl=SECRETS[k] + "/" + self.pins[k]) for k in sorted(names)]

    def project(self, app, kind, enabled, dest, strip=False, account_digest=None, inference_digest=None, chat_digest=None):
        """Only the new bindings, exact environment delta and two release images can change."""
        p = app["properties"]
        cfg = p["configuration"]
        identity = files.identity(self.sub, ROLES[kind]).lower()
        assigned = files.normalized_identity(app["identity"])["userAssignedIdentities"]
        require(identity in assigned and app["identity"]["type"] == "UserAssigned")
        if kind == "inference":
            require(set(assigned) == {identity} and cfg["ingress"]["fqdn"] == HOST)
        target = (inference_digest or self.images["api"]) if kind == "inference" else (account_digest or self.images["api"])
        webui_digest = chat_digest or self.images["webui"]
        ui.check(p, target if enabled else (API if kind == "inference" else ACCOUNT),
                 kind == "inference", webui_digest if enabled else CHAT)
        existing = files.index(files.normalized_config(cfg)["secrets"])
        expected = files.index([dict(s, identity=identity) for s in self.refs(kind)])
        observed = {k: v for k, v in existing.items() if k in SECRETS}
        # A completed rollback deliberately leaves the same unused versioned
        # references in place until all older revisions are inactive.
        require(observed == expected or (not enabled and not observed))
        for k, ref in existing.items():
            require(set(ref) == {"name", "keyVaultUrl", "identity"})
            if k not in expected:
                require(not ref["keyVaultUrl"].lower().startswith(tuple(v.lower() + "/" for v in SECRETS.values())))
        if strip:
            cfg["secrets"] = [s for s in cfg["secrets"] if s["name"] not in expected]
        elif dest and not observed:
            cfg["secrets"].extend(self.refs(kind))
        for volume in p["template"].get("volumes") or []:
            require(not any(item["secretRef"] in SECRETS for item in volume.get("secrets") or []))
        for c in p["template"]["containers"]:
            overlay(c, enabled, dest)
            if c["name"] == "document-worker":
                continue
            if c["name"] == "chat":
                c["image"] = ui.image("chat", webui_digest if dest else CHAT)
            else:
                c["image"] = ui.image(c["name"], target if dest else (API if kind == "inference" else ACCOUNT))

    def verify(self, apps, state, account_digest=None, config=None, after=False, inference_digest=None, chat_digest=None):
        baseline = deepcopy(apps)
        for kind, enabled in zip(ROLES, state):
            self.project(baseline[kind], kind, enabled, False, strip=True,
                         account_digest=account_digest, inference_digest=inference_digest, chat_digest=chat_digest)
            change = self.change
            if kind == "webui" and config:
                # Verify the precise old/new MCP projection, including any
                # retained references. Then hand the unchanged pre-native
                # verifier only its expected active mount and bindings.
                config.project(deepcopy(baseline[kind]), after)
                active = config.active(after)
                change = deepcopy(self.change)
                change.mcp = active
                secrets = baseline[kind]["properties"]["configuration"]["secrets"]
                observed = files.index(secrets)
                for ref in config.stale(active):
                    if ref["name"] in observed:
                        mcp.remove_ref(secrets, observed, ref)
            usage.verify_app(baseline[kind], self.sub, kind, API if kind == "inference" else ACCOUNT,
                             kind == "webui", self.bindings, change, after=True)
        ai = baseline["inference"]["properties"]["configuration"]
        web = baseline["webui"]["properties"]
        account = files.index(files.index(web["template"]["containers"])["account"]["env"])
        require(account["HHC_AI_URL"]["value"] == "https://" + HOST and account["AI_WEBUI_TOKEN"]["secretRef"] == "chat")
        require(files.index(ai["secrets"])["webui"]["keyVaultUrl"]
                == files.index(web["configuration"]["secrets"])["chat"]["keyVaultUrl"])

    def preview(self, apps):
        self.verify(apps, self.source)
        projected = deepcopy(apps)
        idx = int(self.kind == "webui")
        self.project(projected[self.kind], self.kind, self.source[idx], self.destination[idx])
        self.verify(projected, self.destination)
        p = projected[self.kind]["properties"]
        delta = dict(template=p["template"])
        if p["configuration"]["secrets"] != apps[self.kind]["properties"]["configuration"]["secrets"]:
            delta["configuration"] = {"secrets": p["configuration"]["secrets"]}
        body = {"properties": delta}
        evidence = [self.sha, self.stage, self.images, self.pins, body] + [snapshot(apps[k]) for k in ROLES]
        digest = hashlib.sha256(json.dumps(evidence, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
        return digest, body, projected

    def active(self, apps, state, reverting=False, account_digest=None, inference_digest=None, documents_digest=None, chat_digest=None):
        for name, enabled in zip(ROLES, state):
            p = apps[name]["properties"]
            rev = read(self.sub, name, "/revisions/" + p["latestReadyRevisionName"])
            target = (inference_digest or self.images["api"]) if name == "inference" else (account_digest or self.images["api"])
            digest = target if enabled else (API if name == "inference" else ACCOUNT)
            rollback = reverting and self.kind == name
            if name == "webui":
                files.verify_active(rev, p["template"], digest, rollback,
                                    chat_digest=(chat_digest or self.images["webui"]) if enabled else CHAT,
                                    document_digest=documents_digest)
            else:
                ui.serving(rev, digest, True, rollback)
                live = rev["properties"]["template"]
                require(not live.get("initContainers"))
                for k in ("args", "command", "env", "volumeMounts"):
                    require(live["containers"][0].get(k) == p["template"]["containers"][0].get(k))

    def verify_roles(self, apps):
        for role, expected in [("nas-files", self.bindings[0]), (mcp.ROLE, self.change.mcp.ids)] + [
                (role, files.normalized_identity(apps[k]["identity"])["userAssignedIdentities"][
                    files.identity(self.sub, role).lower()]) for k, role in ROLES.items()]:
            actual = b.az("identity", "show", "--name", "hhc-ai-api-" + role, "--resource-group", b.GROUP)
            require(actual["id"].lower() == files.identity(self.sub, role).lower()
                    and all(expected.get(k) and actual[k] == expected[k] for k in mcp.IDS))

    def prepare(self):
        apps = {k: read(self.sub, k) for k in ROLES}
        plan = self.preview(apps)
        self.verify_roles(apps)
        self.active(apps, self.source, self.rollback)
        return plan

    def ready(self, projected):
        current = {k: read(self.sub, k) for k in ROLES}
        p = current[self.kind]["properties"]
        if (p["latestReadyRevisionName"] == projected[self.kind]["properties"]["latestReadyRevisionName"]
                or p["latestRevisionName"] != p["latestReadyRevisionName"]
                or p["provisioningState"] != "Succeeded" or p["runningStatus"] != "Running"):
            return False
        for k in ROLES:
            expected = snapshot(projected[k])
            if k == self.kind:
                expected[2] = p["latestReadyRevisionName"]
            require(snapshot(current[k]) == expected)
        self.verify(current, self.destination)
        self.active(current, self.destination)
        return True


class OfficialUpdate(Release):
    """One reviewed account-image or MCP-config delta on the official runtime."""

    def __init__(self, env, publication):
        stage = env["STAGE"]
        require(stage in OFFICIAL_UPDATES)
        self.base = mcp.pin_json(env["OFFICIAL_RELEASE_BASE"])
        core = {"inference", "account", "chat"}
        expanded = core | {"documents", "documents_integrated"}
        require(self.base.keys() in (core, core | {"documents"}, expanded, expanded | {"compact_resources"}) and all(
            isinstance(pin, str) and re.fullmatch("[0-9a-f]{64}", pin)
            for key, pin in self.base.items() if key not in ("documents_integrated", "compact_resources")))
        self.integrated_before = self.integrated_after = self.base.get("documents_integrated", False)
        self.compact_before = self.compact_after = self.base.get("compact_resources", False)
        require(type(self.integrated_before) is bool and type(self.compact_before) is bool
                and (not self.compact_before or self.integrated_before))
        self.resizing = stage in RESOURCE_UPDATES
        if self.resizing:
            require(self.integrated_before and not self.compact_before)
            self.compact_before, self.compact_after = (True, False) if stage.endswith("-rollback") else (False, True)
        self.consolidating = stage in DOCUMENT_UPDATES
        if self.consolidating:
            require("documents" in self.base and not self.integrated_before)
            self.integrated_before, self.integrated_after = (True, False) if stage.endswith("-rollback") else (False, True)
        document_base = self.base.get("documents", ui.BASELINE["document-worker"])
        runtime = {"api": self.base["inference"], "webui": self.base["chat"], "documents": document_base}
        self.execution = env.get("MIGRATION_EXECUTION", "")
        require(bool(self.execution) == (stage == PRINT_INFERENCE))
        self.migrating = stage == PRINT_MIGRATE
        if self.migrating or self.execution:
            pins = mcp.pin_json(env["PINS"])
            b.parameters("migrate", pins, {}, publication)
            self.migration_pin = pins["migrate"]
        self.worker_images = stage in PRINT_IMAGES
        self.worker_enable = stage in PRINT_ENABLE
        self.profile = env.get("WORKER_PRINT_PROFILE", "")
        if self.worker_images:
            require("documents" in self.base and self.base["inference"] == publication["api"])
        if self.worker_enable:
            require("documents" in self.base and re.fullmatch("[0-9a-f]{64}", self.profile))
            pair = (self.base["inference"], self.base["account"])
            require(pair == (publication["api"], publication["api"]) or
                    (self.integrated_before and pair == PRINT_INTEGRATED_PAIR))
            require(self.integrated_before or self.base["documents"] == publication["documents"])
        super().__init__(dict(env, STAGE="native-official-webui", MIGRATION_EXECUTION=""), runtime)
        self.stage = stage
        self.source = self.destination = NATIVE
        self.rollback = stage.endswith("-rollback")
        self.publication = publication
        self.print_preview = stage in PRINT_UPDATES
        if self.print_preview or self.worker_images:
            require(re.fullmatch("[0-9a-f]{64}", publication["documents"]))
        self.config = None
        self.skill_sharing = stage in SKILL_SHARING_UPDATES
        self.background_tasks = stage in BACKGROUND_TASK_UPDATES
        self.attachment_capacity = stage in ATTACHMENT_CAPACITY_UPDATES
        self.image_inference = stage in IMAGE_INFERENCE_UPDATES
        self.inference_refresh = stage in INFERENCE_REFRESH or stage == PRINT_INFERENCE
        self.chat_refresh = stage in CHAT_REFRESH
        self.image_webui = stage in IMAGE_WEBUI_UPDATES
        self.personal_productivity = stage in PERSONAL_PRODUCTIVITY_UPDATES
        self.nas_rw_update = stage in nas_rw.STAGES
        self.nas_rw = nas_rw.binding(self.sub, env.get("NAS_RW_BINDING", ""))
        require(not self.nas_rw_update or self.nas_rw.pins)
        self.weekly = stage in WEEKLY_UPDATES
        self.weekly_profile = weekly_settings(env.get("WEEKLY_NAS_PATH", ""))
        require(not self.weekly or bool(self.weekly_profile))
        self.kind = "inference" if self.image_inference or self.inference_refresh else "webui"
        self.before = self.after = self.base["account"]
        self.inference_before = self.inference_after = self.base["inference"]
        self.chat_before = self.chat_after = self.base["chat"]
        self.documents_before = self.documents_after = document_base
        self.delivery = stage in printing.STATES
        self.cleanup = stage in (printing.CLEANUP, nas_rw.CLEANUP)
        raw = env.get("PRINT_RELAY_BINDING")
        require(not self.delivery or raw and "documents" in self.base)
        self.print_binding = printing.Binding(stage, self.sub, self.before, raw) if raw else None
        desired = env.get("MCP_CONFIG_DESIRED", "")
        require(bool(desired) == (stage in MCP_UPDATES))
        if stage in MCP_UPDATES:
            config_stage = MCP_UPDATES[stage]
            self.config = mcp.ConfigChange(config_stage, self.sub, ACCOUNT, env["MCP_VERSION_PINS"], desired)
            self.cleanup = config_stage in mcp.CONFIG_CLEANUPS
        elif stage in ACCOUNT_UPDATES or self.consolidating or self.print_preview or self.worker_images:
            target = publication["api"]
            require(target != self.base["account"] and re.fullmatch("[0-9a-f]{64}", target))
            self.after = target
            if (self.print_preview or self.worker_images) and not self.integrated_after:
                self.documents_after = publication["documents"]
            if self.rollback:
                self.documents_before, self.documents_after = self.documents_after, self.documents_before
                self.before, self.after = self.after, self.before
        elif self.image_inference or self.inference_refresh:
            target = publication["api"]
            require(target != self.base["inference"] and re.fullmatch("[0-9a-f]{64}", target))
            self.inference_after = target
            if self.rollback:
                self.inference_before, self.inference_after = self.inference_after, self.inference_before
        elif self.chat_refresh:
            target = publication["webui"]
            require(target != self.base["chat"] and re.fullmatch("[0-9a-f]{64}", target))
            self.chat_after = target
            if self.rollback:
                self.chat_before, self.chat_after = self.chat_after, self.chat_before
        elif self.weekly and not self.rollback:
            require(all(re.fullmatch("[0-9a-f]{64}", publication[key]) for key in ("api", "documents")))
            self.after = publication["api"]
            if not self.integrated_after:
                self.documents_after = publication["documents"]

    def verify(self, apps, state, account_digest=None, config=None, after=False, inference_digest=None):
        # The sharing profile is independently reversible. Account and MCP
        # configuration releases preserve either reviewed sharing state.
        baseline = deepcopy(apps)
        rw_state = self.nas_rw.strip(baseline["webui"])
        if self.nas_rw_update:
            expected = {nas_rw.DEPLOY: ("off", "detached", "active"),
                        nas_rw.ROLLBACK: ("active", "detached"), nas_rw.CLEANUP: ("detached", "off")}[self.stage]
            require(rw_state == expected[-1] if after else rw_state in expected[:-1])
        # Inference must never receive any NAS writer config, mount or identity.
        inference = baseline["inference"]
        require(self.nas_rw.role.lower() not in files.normalized_identity(inference["identity"])["userAssignedIdentities"])
        require(not any(ref["name"] in nas_rw.NAMES or ref["identity"].lower() == self.nas_rw.role.lower()
                        for ref in inference["properties"]["configuration"]["secrets"]))
        for c in inference["properties"]["template"]["containers"]:
            require(not any(e["name"] in nas_rw.ENV_NAMES or e.get("secretRef") in nas_rw.NAMES for e in c.get("env", [])))
            require(not any(m.get("volumeName") == nas_rw.MOUNT["volumeName"] or m.get("mountPath") == nas_rw.MOUNT["mountPath"] for m in c.get("volumeMounts", []) or []))
        require(not any(v["name"] == nas_rw.VOLUME["name"] or any(ref["secretRef"] in nas_rw.NAMES for ref in v.get("secrets", [])) for v in inference["properties"]["template"].get("volumes", []) or []))
        template = baseline["webui"]["properties"]["template"]
        integrated = self.integrated_after if after else self.integrated_before
        compact = self.compact_after if after else self.compact_before
        if self.resizing and not compact:
            require(files.index(template["containers"])["chat"]["resources"] == CHAT_RESOURCES)
        baseline_document_image(template, self.documents_after if after else self.documents_before, integrated, compact)
        containers = files.index(template["containers"])
        chat = containers["chat"]
        account_env = containers["account"]["env"]
        attached = files.identity(self.sub, printing.ROLE).lower() in files.normalized_identity(
            baseline["webui"]["identity"])["userAssignedIdentities"]
        if self.delivery or attached:
            require(self.print_binding and not self.print_preview and PRINT_ENV in account_env)
            self.print_binding.project(baseline["webui"], after)
        rest = json.dumps(baseline).lower()
        require(all(key not in rest for key in printing.Binding.reserved))
        account = containers["account"]
        account_entries = files.index(account["env"])
        weekly_observed = {k: v for k, v in account_entries.items() if k in WEEKLY_ENV_NAMES}
        require(weekly_observed in ({}, self.weekly_profile)
                and all(k in WEEKLY_ENV_NAMES for k in account_entries if k.startswith("HHC_WEEKLY_")))
        if self.weekly:
            require(bool(weekly_observed) == (after != self.rollback))
        require(not {"PRINT_RELAY_IP", "PRINT_C_PROFILE"}.intersection(account_entries))
        print_observed = account_entries.get(PRINT_ENV["name"])
        require(print_observed in (None, PRINT_ENV))
        if self.print_preview:
            require(bool(print_observed) == (after != self.rollback))
        profile = account_entries.get(PRINT_PROFILE)
        if self.worker_images or self.worker_enable:
            require(print_observed and not attached and "HHC_WORKER_TOKEN" in account_entries)
        if self.worker_enable:
            require(bool(profile) == (after != self.rollback))
        if profile:
            require(print_observed and not (self.worker_images or self.delivery or attached or self.print_preview)
                    and re.fullmatch("[0-9a-f]{64}",self.profile)
                    and profile == dict(name=PRINT_PROFILE, value=self.profile))
            account["env"].remove(profile)
        require(PRINT_PROFILE.lower() not in json.dumps(baseline).lower())
        account["env"] = [entry for entry in account["env"] if entry["name"] not in WEEKLY_ENV_NAMES
                          and entry["name"] != PRINT_ENV["name"]]
        observed = {k: v for k, v in files.index(chat["env"]).items() if k in SKILL_SHARING_ENV}
        require(observed in ({}, SKILL_SHARING_ENV))
        if self.skill_sharing:
            require(bool(observed) == (after != self.rollback))
        chat["env"] = [entry for entry in chat["env"] if entry["name"] not in SKILL_SHARING_ENV]
        # Native background features and parallel model selection have their
        # own reviewed on/off state, independent of sharing and MCP config.
        entries = files.index(chat["env"])
        task_env = {key: entries.get(key) for key in BACKGROUND_TASK_NAMES}
        off = {key: dict(name=key, value="false") for key in BACKGROUND_TASK_NAMES}
        on = {key: dict(name=key, value="true") for key in BACKGROUND_TASK_NAMES}
        require(task_env in (off, on))
        if self.background_tasks:
            require((task_env == on) == (after != self.rollback))
        for key in BACKGROUND_TASK_NAMES:
            entries[key]["value"] = "false"
        capacity = {key: entries.get(key) for key in ATTACHMENT_CAPACITY_BASE}
        base = {key: dict(name=key, value=value) for key, value in ATTACHMENT_CAPACITY_BASE.items()}
        raised = {key: dict(name=key, value=value) for key, value in ATTACHMENT_CAPACITY_RAISED.items()}
        require(capacity in (base, raised))
        if self.attachment_capacity:
            require((capacity == raised) == (after != self.rollback))
        for key,value in ATTACHMENT_CAPACITY_BASE.items():
            entries[key]["value"] = value
        # Image generation is a separate, ordered pair of native overlays.
        # Normalize only their exact known settings on the verification copy.
        inference = files.index(baseline["inference"]["properties"]["template"]["containers"])["inference"]
        image_flag = files.index(inference["env"]).get(IMAGE_INFERENCE_ENV["name"])
        require(image_flag in (None, IMAGE_INFERENCE_ENV))
        inference_enabled = image_flag is not None
        image_settings = {key: entry for key,entry in entries.items() if key in IMAGE_WEBUI_PROFILE}
        require(all(key in IMAGE_WEBUI_PROFILE for key in entries if key.startswith(("IMAGE_GENERATION_", "IMAGES_OPENAI_", "IMAGE_EDIT_"))))
        require(image_settings in (IMAGE_WEBUI_BASE, IMAGE_WEBUI_PROFILE))
        webui_enabled = image_settings == IMAGE_WEBUI_PROFILE
        require(not webui_enabled or inference_enabled)
        # Personal tools use the same model metadata as the image profile.
        # Accept only the four exact combinations of the independent flags.
        productivity_flag = entries.get(PERSONAL_PRODUCTIVITY_ENV["name"])
        require(productivity_flag in (None, PERSONAL_PRODUCTIVITY_ENV))
        productivity_enabled = productivity_flag is not None
        require(entries["DEFAULT_MODEL_METADATA"] == dict(
            name="DEFAULT_MODEL_METADATA", value=image_model_metadata(webui_enabled, productivity_enabled)))
        if self.personal_productivity:
            require(productivity_enabled == (after != self.rollback))
        if productivity_enabled:
            chat["env"].remove(productivity_flag)
        if self.image_inference:
            require(not webui_enabled and inference_enabled == (after != self.rollback))
        if self.image_webui:
            require(inference_enabled and webui_enabled == (after != self.rollback))
        if inference_enabled:
            inference["env"].remove(image_flag)
        if webui_enabled:
            chat["env"] = [entry for entry in chat["env"]
                           if entry["name"] not in IMAGE_WEBUI_PROFILE or entry["name"] in IMAGE_WEBUI_BASE]
            entries["ENABLE_IMAGE_GENERATION"]["value"] = "false"
        entries["DEFAULT_MODEL_METADATA"]["value"] = image_model_metadata(False)
        super().verify(baseline, state, account_digest, config, after, inference_digest,
                       chat_digest=self.chat_after if after else self.chat_before)

    def preview(self, apps):
        self.verify(apps, NATIVE, self.before, self.config, inference_digest=self.inference_before)
        projected = deepcopy(apps)
        if self.worker_enable:
            template = projected["webui"]["properties"]["template"]
            env = files.index(template["containers"])["account"]["env"]
            entry = dict(name=PRINT_PROFILE, value=self.profile)
            if self.rollback:
                env.remove(entry)
            else:
                env.append(entry)
            body = {"properties": {"template":template}}
        elif self.delivery:
            body = self.print_binding.patch(projected["webui"])
        elif self.config:
            body = self.config.patch(projected["webui"])
        elif self.nas_rw_update:
            body = self.nas_rw.patch(projected["webui"], self.stage)
        elif self.skill_sharing:
            template = projected["webui"]["properties"]["template"]
            chat = files.index(template["containers"])["chat"]
            if self.rollback:
                chat["env"] = [entry for entry in chat["env"] if entry["name"] not in SKILL_SHARING_ENV]
            else:
                chat["env"].extend(deepcopy(list(SKILL_SHARING_ENV.values())))
            body = {"properties": {"template": template}}
        elif self.background_tasks:
            template = projected["webui"]["properties"]["template"]
            chat = files.index(template["containers"])["chat"]
            entries = files.index(chat["env"])
            for name in BACKGROUND_TASK_NAMES:
                entries[name]["value"] = "false" if self.rollback else "true"
            body = {"properties": {"template": template}}
        elif self.attachment_capacity:
            template = projected["webui"]["properties"]["template"]
            entries = files.index(files.index(template["containers"])["chat"]["env"])
            capacity = ATTACHMENT_CAPACITY_BASE if self.rollback else ATTACHMENT_CAPACITY_RAISED
            for name,value in capacity.items():
                entries[name]["value"] = value
            body = {"properties": {"template": template}}
        elif self.image_inference or self.inference_refresh:
            template = projected["inference"]["properties"]["template"]
            inference = files.index(template["containers"])["inference"]
            inference["image"] = ui.image("inference", self.inference_after)
            if self.image_inference:
                if self.rollback:
                    inference["env"].remove(IMAGE_INFERENCE_ENV)
                else:
                    inference["env"].append(deepcopy(IMAGE_INFERENCE_ENV))
            body = {"properties": {"template": template}}
        elif self.image_webui:
            template = projected["webui"]["properties"]["template"]
            chat = files.index(template["containers"])["chat"]
            entries = files.index(chat["env"])
            if self.rollback:
                chat["env"] = [entry for entry in chat["env"]
                               if entry["name"] not in IMAGE_WEBUI_PROFILE or entry["name"] in IMAGE_WEBUI_BASE]
                entries["ENABLE_IMAGE_GENERATION"]["value"] = "false"
            else:
                entries["ENABLE_IMAGE_GENERATION"]["value"] = "true"
                chat["env"].extend(deepcopy([entry for key,entry in IMAGE_WEBUI_PROFILE.items() if key not in IMAGE_WEBUI_BASE]))
            productivity_enabled = PERSONAL_PRODUCTIVITY_ENV["name"] in entries
            entries["DEFAULT_MODEL_METADATA"]["value"] = image_model_metadata(not self.rollback, productivity_enabled)
            body = {"properties": {"template": template}}
        elif self.personal_productivity:
            template = projected["webui"]["properties"]["template"]
            chat = files.index(template["containers"])["chat"]
            entries = files.index(chat["env"])
            if self.rollback:
                chat["env"].remove(PERSONAL_PRODUCTIVITY_ENV)
            else:
                chat["env"].append(deepcopy(PERSONAL_PRODUCTIVITY_ENV))
            image_enabled = entries["ENABLE_IMAGE_GENERATION"]["value"] == "true"
            entries["DEFAULT_MODEL_METADATA"]["value"] = image_model_metadata(image_enabled, not self.rollback)
            body = {"properties": {"template": template}}
        elif self.chat_refresh:
            template = projected["webui"]["properties"]["template"]
            files.index(template["containers"])["chat"]["image"] = ui.image("chat", self.chat_after)
            body = {"properties": {"template": template}}
        elif self.resizing:
            template = projected["webui"]["properties"]["template"]
            containers = files.index(template["containers"])
            containers["account"]["resources"] = deepcopy(ACCOUNT_RESOURCES if self.compact_after else DOCUMENT_RESOURCES)
            containers["chat"]["resources"] = deepcopy(ACCOUNT_RESOURCES if self.compact_after else CHAT_RESOURCES)
            body = {"properties": {"template": template}}
        elif self.consolidating:
            template = projected["webui"]["properties"]["template"]
            containers = files.index(template["containers"])
            account = containers["account"]
            account["image"] = ui.image("account", self.after)
            if self.rollback:
                account["resources"] = deepcopy(ACCOUNT_RESOURCES)
                template["containers"].append(legacy_document(self.documents_after))
            else:
                document = containers["document-worker"]
                require(document == legacy_document(self.documents_before) and account["resources"] == ACCOUNT_RESOURCES)
                account["resources"] = deepcopy(DOCUMENT_RESOURCES)
                template["containers"].remove(document)
            body = {"properties": {"template": template}}
        elif self.weekly:
            template = projected["webui"]["properties"]["template"]
            containers = files.index(template["containers"])
            account = containers["account"]
            if self.rollback:
                account["env"] = [entry for entry in account["env"] if entry["name"] not in WEEKLY_ENV_NAMES]
            else:
                account["image"] = ui.image("account", self.after)
                if not self.integrated_after:
                    containers["document-worker"]["image"] = ui.image("document-worker", self.documents_after)
                account["env"].extend(deepcopy(list(self.weekly_profile.values())))
            body = {"properties": {"template": template}}
        else:
            template = projected["webui"]["properties"]["template"]
            containers = files.index(template["containers"])
            containers["account"]["image"] = ui.image("account", self.after)
            if self.print_preview:
                if self.rollback:
                    containers["account"]["env"].remove(PRINT_ENV)
                else:
                    containers["account"]["env"].append(deepcopy(PRINT_ENV))
            if (self.print_preview or self.worker_images) and not self.integrated_after:
                containers["document-worker"]["image"] = ui.image("document-worker", self.documents_after)
            body = {"properties": {"template": template}}
        self.verify(projected, NATIVE, self.after, self.config, after=True, inference_digest=self.inference_after)
        evidence = [self.sha, self.stage, self.publication, self.base, self.pins, body,
                    self.config.current.pins if self.config else None,
                    self.config.desired.pins if self.config else None,
                    self.nas_rw.pins] + [snapshot(apps[k]) for k in ROLES]
        if self.delivery:
            # The ARM assignment body names the resource, not the current identity.
            evidence.append(self.print_binding.ids)
        digest = hashlib.sha256(json.dumps(evidence, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
        return digest, body, projected

    def prepare(self):
        apps = {k: read(self.sub, k) for k in ROLES}
        plan = self.preview(apps)
        self.verify_roles(apps)
        if self.delivery:
            self.print_binding.verify_role(b.az("identity", "show", "--resource-group", b.GROUP,
                                                "--name", "hhc-ai-api-" + printing.ROLE))
        if self.nas_rw.pins and (self.nas_rw_update or self.nas_rw.state(apps["webui"]) != "off"):
            actual = b.az("identity", "show", "--name", "hhc-ai-api-" + nas_rw.ROLE, "--resource-group", b.GROUP)
            require(actual["id"].lower() == self.nas_rw.role.lower() and
                    all(actual[k] == self.nas_rw.pins[k] for k in mcp.IDS))
        self.active(apps, NATIVE, self.rollback, self.before, self.inference_before,
                    "integrated" if self.integrated_before else self.documents_before,
                    chat_digest=self.chat_before)
        if self.cleanup:
            mcp.only_current(read(self.sub, "webui", "/revisions"),
                             apps["webui"]["properties"]["latestReadyRevisionName"])
        self.previous = {k: snapshot(apps[k]) for k in ROLES}
        if self.migrating or self.execution:
            return self.migration_plan(plan, read(self.sub, "migrate"), read(self.sub, "migrate", "/executions"))
        return plan

    def migration_plan(self, plan, job, runs):
        digest, body, projected = plan
        override = usage.migration(self.sub, job, runs, self.publication["api"], self.migration_pin, self.execution)
        evidence = [digest, self.migration_pin, self.execution, override, job["identity"],
                    job["properties"]["configuration"], job["properties"]["template"],
                    sorted(r["name"] for r in runs["value"])]
        digest = hashlib.sha256(json.dumps(evidence, sort_keys=True).encode()).hexdigest()
        return digest, override if self.migrating else body, projected

    def ready(self, projected):
        current = {k: read(self.sub, k) for k in ROLES}
        p = current[self.kind]["properties"]
        same = p["latestReadyRevisionName"] == projected[self.kind]["properties"]["latestReadyRevisionName"]
        if (not self.cleanup and same or p["latestRevisionName"] != p["latestReadyRevisionName"] or
                p["provisioningState"] != "Succeeded" or p["runningStatus"] != "Running"):
            return False
        if self.cleanup and all(snapshot(current[k]) == self.previous[k] for k in ROLES):
            return False  # App-level changes may not create a new revision.
        for k in ROLES:
            expected = snapshot(projected[k])
            if k == self.kind:
                expected[2] = p["latestReadyRevisionName"]
            require(snapshot(current[k]) == expected)
        self.verify(current, NATIVE, self.after, self.config, after=True, inference_digest=self.inference_after)
        self.active(current, NATIVE, account_digest=self.after, inference_digest=self.inference_after,
                    documents_digest="integrated" if self.integrated_after else self.documents_after,
                    chat_digest=self.chat_after)
        if self.cleanup:
            mcp.only_current(read(self.sub, "webui", "/revisions"), p["latestReadyRevisionName"])
        return True


def url(sub, kind, path=""):
    return "https://management.azure.com" + b.resource_id(sub, kind) + path + "?api-version=" + b.API


def read(sub, kind, path=""):
    return b.az("rest", "--method", "get", "--url", url(sub, kind, path))


def main():
    env = os.environ
    require(b.az("account", "show")["id"] == env["SUBSCRIPTION"])
    require(Path("receipt/revision").read_text().strip() == env["GITHUB_SHA"])
    publication = b.images(Path("receipt/images").read_text().splitlines())
    release = OfficialUpdate(env, publication) if env["STAGE"] in OFFICIAL_UPDATES else Release(env, publication)
    digest, body, projected = release.prepare()
    for kind, app in projected.items():
        p = app["properties"]
        print(kind, p["latestReadyRevisionName"], "target", [(c["name"], c["image"]) for c in p["template"]["containers"]])
    print(release.stage, "pinned references", [(ref["name"], release.pins[ref["name"]]) for ref in release.refs(release.kind)])
    if release.stage in printing.STATES:
        print("Account-only print relay", *printing.STATES[release.stage], "mTLS 15446. No image or NAS changes.")
    elif isinstance(release, OfficialUpdate) and release.config:
        for label, binding in (("Current baseline", release.config.current), ("Desired", release.config.desired)):
            print(label, [(ref["name"], ref["keyVaultUrl"].rsplit("/", 1)[1]) for ref in binding.refs
                          if ref["name"] in {binding.names.get("catalog"), binding.names.get(mcp.CANVA)}])
        print("MCP config only; account, inference, chat, identities and all other runtime settings pinned.")
    elif release.stage == PRINT_MIGRATE:
        print("Worker schema migration, one execution override only", publication["api"])
    elif release.stage in PRINT_IMAGES:
        print("Account and documents images only. Preserve preview, no print dispatch.")
    elif release.stage in PRINT_ENABLE:
        print("Windows physical dispatch profile", "remove" if release.rollback else "enable", release.profile)
    elif isinstance(release, OfficialUpdate) and release.print_preview:
        print("Account and document-worker images with proof-only MCP flag", "removed" if release.rollback else "enabled")
        print("No print relay binding, job submission, network or credential changes.")
    elif isinstance(release, OfficialUpdate) and release.skill_sharing:
        print("Native Skill sharing permissions only,",
              "removed" if release.rollback else "enabled", list(SKILL_SHARING_ENV))
        print("Preserve all images, other settings and existing Skill access grants.")
    elif isinstance(release, OfficialUpdate) and release.background_tasks:
        print("Native background-task and multi-model preferences only,",
              "disabled" if release.rollback else "enabled", list(BACKGROUND_TASK_NAMES))
        print("Preserve all images, existing memory settings, other features and all bindings.")
    elif isinstance(release, OfficialUpdate) and release.attachment_capacity:
        print("Native file attachment size/count only;",
              ATTACHMENT_CAPACITY_BASE if release.rollback else ATTACHMENT_CAPACITY_RAISED)
        print("Preserve all images, PDF extraction and inference limits, other features and bindings.")
    elif isinstance(release, OfficialUpdate) and release.inference_refresh:
        print("Inference image only; preserve feature flags, account, chat, identities, quota and bindings.")
    elif isinstance(release, OfficialUpdate) and release.chat_refresh:
        print("Official chat image only; preserve all resources, settings, account, inference, identities and mounts.")
    elif isinstance(release, OfficialUpdate) and release.image_inference:
        print("Inference image + native image generation flag only;", "removed" if release.rollback else "enabled")
        print("Preserve account, official chat, all identity bindings, quota and other runtime settings.")
    elif isinstance(release, OfficialUpdate) and release.image_webui:
        print("Native image generation chat settings only;", "removed" if release.rollback else "enabled")
        print("Preserve all images, settings outside this profile and native image inference pin.")
    elif isinstance(release, OfficialUpdate) and release.resizing:
        print("Resource allocation only:", "0.5 vCPU/1 GiB to 2 vCPU/4 GiB" if release.rollback else "2 vCPU/4 GiB to 0.5 vCPU/1 GiB")
        print("Preserve both images, all environment settings, identities, mounts, database and inference.")
    elif isinstance(release, OfficialUpdate) and release.consolidating:
        print("Account image and bounded document execution; legacy container", "restored" if release.rollback else "removed")
        print("Application allocation decreases from 2.25 vCPU/4.5 GiB to 2 vCPU/4 GiB on consolidation; inference and chat pinned.")
    elif isinstance(release, OfficialUpdate) and release.nas_rw_update:
        print("NAS RW pilot configuration only; preserve all images, other profiles and RO bindings.")
        print("Only account receives the dedicated mount and environment. Rollback removes them; cleanup detaches pinned refs and identity after older revisions are inactive.")
    elif isinstance(release, OfficialUpdate) and release.personal_productivity:
        print("Native personal productivity categories only;", "removed" if release.rollback else "enabled",
              list(PERSONAL_PRODUCTIVITY_TOOLS), PERSONAL_PRODUCTIVITY_ENV["name"])
        print("Preserve all images, other model categories, sharing and settings.")
    elif isinstance(release, OfficialUpdate) and release.weekly:
        print("Published weekly reader only;", "disabled" if release.rollback else "enabled", list(WEEKLY_ENV_NAMES))
        print("Preserve inference, official chat, existing print profile, storage and identities.")
    elif isinstance(release, OfficialUpdate):
        print("Account sidecar image only; inference, chat, identities and all bindings pinned.")
    else:
        print("No identity, ingress, DB, quota, route or mount change. Rollback retains pinned references.")
    print("Review SHA256", digest, flush=True)
    if not env["REVIEWED"]:
        return
    require(env["REVIEWED"] == digest and release.prepare()[0] == digest)
    if release.stage == PRINT_MIGRATE:
        usage.run_migration(release.sub, lambda *args: url(release.sub, *args),
                            lambda *args: read(release.sub, *args), publication["api"], release.migration_pin, body)
        return
    files.patch(url(release.sub, release.kind), body)
    b.wait(lambda: release.ready(projected))
    print("Verified official rollout stage", release.stage)


if __name__ == "__main__":
    try:
        main()
    except Exception:
        raise SystemExit("Native release stopped. Check both revisions before retrying.") from None
