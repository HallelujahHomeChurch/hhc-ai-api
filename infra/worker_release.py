"""Reviewed worker bindings and image changes over the deployed usage release."""
from copy import deepcopy
import json
import re

from bootstrap import require
import mcp_release as mcp
import nas_files_release as files
import webui_account as ui

DEPLOY, ROLLBACK, CLEANUP = "worker-webui", "worker-webui-rollback", "worker-webui-cleanup"
REFRESH, REVERT = "worker-webui-history", "worker-webui-history-rollback"
SESSION, UNDO_SESSION = "worker-webui-session", "worker-webui-session-rollback"
VIEW, UNDO_VIEW = "worker-webui-view", "worker-webui-view-rollback"
SOUL, UNDO_SOUL = "worker-webui-soul", "worker-webui-soul-rollback"
IMAGE_ONLY = (SESSION, UNDO_SESSION, VIEW, UNDO_VIEW, SOUL, UNDO_SOUL)
VIEW_IMAGE = "cbc4bdff2eaed4120652876f8f09a7540d1fe4b115e93d96c2d553189c2d7952"
SESSION_IMAGE = "87c91fdb475ea199939d66ac62a931cdb7c0963cc13b843403279270a6d46cdf"
HISTORY_IMAGE = "2de076985cb54d621a9c0b2bf304c1a3d7dd5e30a04357b631351619327f5773"
TEMPORARY = "USER_PERMISSIONS_CHAT_TEMPORARY_ENFORCED"
BOUND_IMAGE = "2f382886161db4f3a3f90e3e70030b71f3bd13e4948c425accc28e4e2c146cb3"
PERSONAL_BASE = "556c009507d5772140b1af51980743ab5a94cc2d76636eb6202caa500e408813"
NATIVE_ACCOUNT_BASE = "78ee4dab997236594eadd00a8ea22596dc1ed3a345899469c942fefd80f78a7d"
INTEGRATED_ACCOUNT_BASE = "98e459ceff0240ac82b5dd41a262b06d7827e63b74ea0d3c50b105c93c06cef8"
MEMORY_ACCOUNT_BASE = "9215876e67c6b8796064f4093265c17d1b666ab5bac9c33b1a70a8b0c7a10406"
BRANDING_ACCOUNT_BASE = "257337c3814bf8fb40dd5250ecd4d0c23394de5b1ebbfcae7ecfe2ae4d889db5"
FULL_ACCOUNT_BASE = "45e3cceb11a2f15a75dbd88d19e5ff478e3391a7e3504847064b53c771fc8c27"
# Replace only with the verified #48 account image from its production receipt.
FILES_ACCOUNT_BASE = "2dae1540af15643c69c84d5cc94c42f3acfb742b9bb9f4066a57bc62b926b1b3"
# P2B uses one immutable api artifact for both account and inference.
VISION_IMAGE = "356cc8cadd7f0857f8813fddf000127021c76fc647ba2db1f04d4e53bf71654e"
PYTHON_RUNTIME = "1458e5ca5e2ee8410e0e9e26b5cdb77017239b233a5510254f60f75a4c8fd325"
# P4A changes account + chat together after P3A has been verified.
PYTHON_ACCOUNT_BASE = "d85eb57de39a0647d3fc6744b57274c256adc3f10466878bafe37805d874e981"
PYTHON_CHAT_BASE = "a80eea6f64281b8ab79a1228d4e1e1a45620a847a984b9196b546d5fa03ada78"
SUBAGENT_ACCOUNT_BASE = "4316a4eccd8376a8b4826079ca2239bccb46cfb06af70d4df66d5936e2bc0add"
SUBAGENT_CHAT_BASE = "f56efc1c97efe70012cb9a80bec1cd2018a2f02bf0c1a83046eb05b5db0dc823"
ADMISSION_ORIGIN = "https://account-api.internal.gentleriver-81abd7bc.eastasia.azurecontainerapps.io"
ADMISSION_VAULT = "https://alive-account-private-kv.vault.azure.net/secrets/account-webui-private-token/"
ADMISSION_ENV = dict(name="HHC_ACCOUNT_ADMISSION_TOKEN", secretRef="account-webui-private-token")
MODE = "DEFAULT_MODEL_PARAMS"
INTERFACE = "DEFAULT_INTERFACE_SETTINGS"
MEMORY_OFF, MEMORY_ON = '{"memory":false}', '{"memory":true}'
STATES = {DEPLOY: ("off", "bound"), ROLLBACK: ("bound", "detached"), CLEANUP: ("detached", "off"),
          REFRESH: ("bound", "bound"), REVERT: ("bound", "bound"),
          **{stage: ("bound", "bound") for stage in (*IMAGE_ONLY, *mcp.STATES)}}
ENV = {"name": "HHC_WORKER_TOKEN", "secretRef": "worker-token"}


def compact(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":"))


NATIVE_BASE_ENV = {
    "ENABLE_PLUGINS": "false",
    "ENABLE_MEMORIES": "false",
    "ENABLE_TOOL_SERVERS": "false",
    "DEFAULT_MODEL_METADATA": compact({"capabilities": {"builtin_tools": False, "vision": False,
                                                       "file_upload": False}}),
}
# The builtinTools categories come from Open WebUI v0.14.2 utils/tools.py;
# upstream defaults unspecified categories to enabled.
BUILTIN_TOOLS = {key: key in ("skills", "memory") for key in (
    "artifacts", "automations", "calendar", "canvas", "channels", "chats", "code_interpreter",
    "files", "image_generation", "knowledge", "memory", "models", "notes", "notifications",
    "skills", "subagents", "tasks", "time", "todos", "tools", "user_input", "users",
    "video_generation", "visualizations", "web_search")}
NATIVE_INTEGRATED_ENV = {
    # The pinned upstream master switch gates MCP, even when TOOL_SERVERS is true.
    "ENABLE_PLUGINS": "true",
    "ENABLE_MEMORIES": "true",
    "ENABLE_TOOL_SERVERS": "true",
    "DEFAULT_MODEL_METADATA": compact({"capabilities": {"builtin_tools": True, "vision": False,
                                                       "file_upload": False},
                                       "toolIds": ["server:mcp:hhc"], "builtinTools": BUILTIN_TOOLS}),
    "TOOL_SERVER_CONNECTIONS": compact([{
        "type": "mcp", "url": "http://127.0.0.1:8082/mcp", "path": "", "auth_type": "session", "key": "",
        "info": {"id": "hhc", "name": "HHC 工具"},
        "config": {"enable": True, "access_grants": [{"principal_type": "user", "principal_id": "*",
                                                      "permission": "read"}]},
    }]),
    INTERFACE: MEMORY_OFF,
    "ENABLE_MEMORY_BACKGROUND_REVIEW": "false",
    "MEMORIES_USER_CHAR_LIMIT": "4096",
    "EMBEDDING_ENGINE": "openai",
    "EMBEDDING_MODEL": "text-embedding-3-small",
    "EMBEDDING_OPENAI_API_BASE_URL": "http://127.0.0.1:8082",
    "EMBEDDING_OPENAI_API_KEY": "local-only",
    "EMBEDDING_BATCH_SIZE": "8",
}
FULL_SEARCH_BASE_ENV = {
    "ENABLE_WEB_SEARCH": "false",
    "USER_PERMISSIONS_FEATURES_WEB_SEARCH": "false",
    "DEFAULT_MODEL_METADATA": NATIVE_INTEGRATED_ENV["DEFAULT_MODEL_METADATA"],
}
FULL_SEARCH_ENV = {
    "ENABLE_WEB_SEARCH": "true",
    "USER_PERMISSIONS_FEATURES_WEB_SEARCH": "true",
    "DEFAULT_MODEL_METADATA": compact({"capabilities": {"builtin_tools": True, "vision": False,
                                                       "file_upload": False, "web_search": True},
                                       "toolIds": ["server:mcp:hhc"],
                                       "builtinTools": {**BUILTIN_TOOLS, "web_search": True},
                                       "defaultFeatureIds": ["web_search"]}),
    # The standard image otherwise defaults to local Chroma; the slim image uses Postgres.
    "VECTOR_DB": "pgvector",
    "WEB_SEARCH_ENGINE": "duckduckgo",
    "DDGS_BACKEND": "duckduckgo",
    "WEB_SEARCH_RESULT_COUNT": "3",
    "WEB_SEARCH_CONCURRENT_REQUESTS": "1",
    "WEB_LOADER_CONCURRENT_REQUESTS": "1",
    "WEB_FETCH_MAX_CONTENT_LENGTH": "12000",
    "FILE_MAX_SIZE": "8",
    "ENABLE_LOCAL_WEB_FETCH": "false",
    "WEB_SEARCH_TRUST_ENV": "false",
    "WEB_LOADER_ENGINE": "safe_web",
    "ENABLE_WEB_LOADER_SSL_VERIFICATION": "true",
    "WEB_LOADER_TIMEOUT": "10",
    "AIOHTTP_CLIENT_ALLOW_REDIRECTS": "false",
}


def reviewed_env(chat, source, target, keys):
    entries = files.index(chat["env"])
    for key in keys:
        entry = entries.get(key)
        require(entry == (dict(name=key, value=source[key]) if key in source else None))
        if key not in target:
            if entry is not None:
                chat["env"].remove(entry)
        elif entry is None:
            chat["env"].append(dict(name=key, value=target[key]))
        else:
            entry["value"] = target[key]


def native_env(chat, integrated, destination, memory_default=False):
    """Verify the exact reviewed settings, then change only those settings."""
    entries = files.index(chat["env"])
    for key in ("ENABLE_TOOLS", "ENABLE_FUNCTIONS", "ENABLE_TETHER"):
        require(entries.get(key) == dict(name=key, value="false"))
    source = ({**NATIVE_INTEGRATED_ENV, INTERFACE: MEMORY_ON if memory_default else MEMORY_OFF}
              if integrated else NATIVE_BASE_ENV)
    target = NATIVE_INTEGRATED_ENV if destination else NATIVE_BASE_ENV
    reviewed_env(chat, source, target, NATIVE_INTEGRATED_ENV)


def full_search_env(chat, full, destination):
    entries = files.index(chat["env"])
    for key in ("USER_PERMISSIONS_CHAT_FILE_UPLOAD", "USER_PERMISSIONS_CHAT_WEB_UPLOAD", "ENABLE_CODE_EXECUTION",
                "ENABLE_CODE_INTERPRETER", "USER_PERMISSIONS_FEATURES_CODE_INTERPRETER", "ENABLE_AUTOMATIONS",
                "ENABLE_IMAGE_GENERATION", "ENABLE_VIDEO_GENERATION"):
        require(entries.get(key) == dict(name=key, value="false"))
    source = FULL_SEARCH_ENV if full else FULL_SEARCH_BASE_ENV
    target = FULL_SEARCH_ENV if destination else FULL_SEARCH_BASE_ENV
    reviewed_env(chat, source, target, FULL_SEARCH_ENV)


FILE_BASE_ENV = {
    "USER_PERMISSIONS_CHAT_FILE_UPLOAD": "false",
    "DEFAULT_MODEL_METADATA": FULL_SEARCH_ENV["DEFAULT_MODEL_METADATA"],
    "FILE_MAX_SIZE": FULL_SEARCH_ENV["FILE_MAX_SIZE"],
    "DDGS_BACKEND": FULL_SEARCH_ENV["DDGS_BACKEND"],
}


def attachment_settings(vision):
    meta = json.loads(FILE_BASE_ENV["DEFAULT_MODEL_METADATA"])
    meta["capabilities"].update(file_upload=True, file_context=True, vision=vision)
    return {"DEFAULT_MODEL_METADATA": compact(meta),
            "ALLOWED_FILE_EXTENSIONS": "txt,md,csv,pdf,docx,pptx,xlsx" + (",png,jpg,jpeg" if vision else "")}


def personal_files_env(app, caller, enabled, destination):
    containers = files.index(app["properties"]["template"]["containers"])
    account, chat = containers["account"], containers["chat"]
    assigned = files.normalized_identity(app["identity"])["userAssignedIdentities"].get(caller, {})
    client = assigned.get("clientId")
    require(isinstance(client, str) and re.fullmatch("[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}", client))
    env = files.index(account["env"])
    require(env.get("AZURE_CLIENT_ID") == dict(name="AZURE_CLIENT_ID", value=client))
    require(env.get("DOCUMENT_STORAGE") == dict(name="DOCUMENT_STORAGE", value="hhcaidocuments"))
    settings = attachment_settings(False)
    profile = {
        "USER_PERMISSIONS_CHAT_FILE_UPLOAD": "true",
        "DEFAULT_MODEL_METADATA": settings["DEFAULT_MODEL_METADATA"],
        "FILE_MAX_SIZE": "7", "FILE_MAX_COUNT": "4",
        "DDGS_BACKEND": "auto",
        "ALLOWED_FILE_EXTENSIONS": settings["ALLOWED_FILE_EXTENSIONS"],
        "RETRIEVAL_FULL_CONTEXT": "true", "BYPASS_EMBEDDING_AND_RETRIEVAL": "true",
        "PDF_LOADER_MAX_CONTENT_BYTES": "8388608", "PDF_LOADER_MAX_TEXT_CHARS": "120000",
        "PDF_EXTRACT_IMAGES": "false", "STORAGE_LOCAL_CACHE": "false", "STORAGE_PROVIDER": "azure",
        "AZURE_STORAGE_ENDPOINT": "https://hhcaidocuments.blob.core.windows.net",
        "AZURE_STORAGE_CONTAINER_NAME": "webui-files", "AZURE_CLIENT_ID": client,
    }
    # Reject alternate credentials, storage redirects and legacy limit aliases.
    for key in files.index(chat["env"]):
        if key.upper().startswith(("AZURE_", "STORAGE_", "IDENTITY_", "MSI_", "RAG_FILE_", "RAG_ALLOWED_FILE_", "RAG_FULL_CONTEXT")):
            require(key in profile)
    reviewed_env(chat, profile if enabled else FILE_BASE_ENV, profile if destination else FILE_BASE_ENV, profile)


def vision_env(chat, enabled, destination):
    # Only these two settings distinguish the vision profile from P2A.
    base, vision = attachment_settings(False), attachment_settings(True)
    reviewed_env(chat, vision if enabled else base, vision if destination else base, base)


def browser_python_settings():
    """The P3A overlay on the exact P2B profile."""
    base = {**attachment_settings(True), "ENABLE_CODE_EXECUTION": "false",
            "ENABLE_CODE_INTERPRETER": "false", "USER_PERMISSIONS_FEATURES_CODE_INTERPRETER": "false"}
    meta = json.loads(base["DEFAULT_MODEL_METADATA"])
    meta["capabilities"]["code_interpreter"] = True
    meta["builtinTools"]["code_interpreter"] = True
    profile = {**base, "DEFAULT_MODEL_METADATA": compact(meta), "ENABLE_CODE_INTERPRETER": "true",
               "USER_PERMISSIONS_FEATURES_CODE_INTERPRETER": "true", "CODE_INTERPRETER_ENGINE": "pyodide"}
    return base, profile


def browser_python_env(chat, enabled, destination):
    base, profile = browser_python_settings()
    for key in files.index(chat["env"]):
        if key.upper().startswith(("CODE_INTERPRETER_", "CODE_EXECUTION_", "JUPYTER_", "PYODIDE_")):
            require(key in profile)
    reviewed_env(chat, profile if enabled else base, profile if destination else base, profile)


def subagent_env(app, enabled, destination):
    """Overlay only foreground Subagent on the exact P3A profile."""
    containers = files.index(app["properties"]["template"]["containers"])
    account, chat = containers["account"], containers["chat"]
    _, python = browser_python_settings()
    base = {"DEFAULT_MODEL_METADATA": python["DEFAULT_MODEL_METADATA"]}
    meta = json.loads(base["DEFAULT_MODEL_METADATA"])
    meta["builtinTools"]["subagents"] = True
    profile = {
        "DEFAULT_MODEL_METADATA": compact(meta),
        "ENABLE_SUBAGENTS": "true", "USER_PERMISSIONS_FEATURES_SUBAGENTS": "true",
        "SUBAGENTS_MAX_CONCURRENT": "2", "SUBAGENTS_MAX_ITERATIONS": "6",
        "SUBAGENTS_MAX_OUTPUT": "6000",
        "SUBAGENTS_MODEL_IDS": "hhc-chat,gpt-6.1-terra,gpt-6.2-sol,gpt-6.3-astra",
    }
    require(files.index(chat["env"]).get("ENABLE_AUTOMATIONS") == dict(name="ENABLE_AUTOMATIONS", value="false"))
    flag = "WEBUI_NATIVE_SUBAGENTS"
    for name, container in containers.items():
        for key in files.index(container.get("env") or []):
            if key == flag:
                require(name == "account")
            elif key.upper().startswith("SUBAGENTS_") or key in ("ENABLE_SUBAGENTS", "USER_PERMISSIONS_FEATURES_SUBAGENTS"):
                require(name == "chat" and key in profile)
    account_on = {flag: "true"}
    reviewed_env(account, account_on if enabled else {}, account_on if destination else {}, account_on)
    reviewed_env(chat, profile if enabled else base, profile if destination else base, profile)


def automation_env(app, enabled, destination):
    template = app["properties"]["template"]
    containers = files.index(template["containers"])
    account, chat = containers["account"], containers["chat"]
    require(template["scale"]["maxReplicas"] == template["scale"]["minReplicas"] == 1)
    require(files.index(chat["env"]).get("UVICORN_WORKERS") == dict(name="UVICORN_WORKERS", value="1"))
    profile = dict(ENABLE_AUTOMATIONS="true", HHC_NATIVE_AUTOMATIONS="true",
                   USER_PERMISSIONS_FEATURES_AUTOMATIONS="true", ENABLE_AUTOMATION_WEBHOOKS="false",
                   USER_PERMISSIONS_AUTOMATIONS_ALLOW_SHARING="false")
    base = dict(ENABLE_AUTOMATIONS="false")
    flags = dict(WEBUI_NATIVE_AUTOMATIONS="true", HHC_ACCOUNT_ADMISSION_ORIGIN=ADMISSION_ORIGIN)
    for name, container in containers.items():
        for key in files.index(container.get("env") or []):
            if "AUTOMATION" in key.upper() or "ADMISSION" in key.upper() and key != "WEBUI_ADMISSION":
                require(name == "chat" and key in profile or
                        name == "account" and key in (*flags, ADMISSION_ENV["name"]))
    reviewed_env(chat, profile if enabled else base, profile if destination else base, profile)
    reviewed_env(account, flags if enabled else {}, flags if destination else {}, flags)
    entry = files.index(account["env"]).get(ADMISSION_ENV["name"])
    require(entry == (ADMISSION_ENV if enabled else None))
    if enabled:
        account["env"].remove(entry)
    require(ADMISSION_ENV["secretRef"] not in json.dumps(template))
    if destination:
        account["env"].append(ADMISSION_ENV.copy())


def python_profile(stage, target, runtime_base):
    # P3 and P4 config-only changes must match the same receipt for both containers.
    # P2A and P2B kept the earlier full WebUI image.
    return stage in (*mcp.PYTHON_UI, *mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI) or (
        stage in mcp.CONFIG_STAGES and bool(runtime_base) and bool(re.fullmatch("[0-9a-f]{64}", VISION_IMAGE))
        and target not in (FULL_ACCOUNT_BASE, FILES_ACCOUNT_BASE, VISION_IMAGE))


class Transition:
    def __init__(self, stage, sub, target, raw, mcp_pins="", dispatch_pin="", native_base="", mcp_desired="",
                 runtime_target="", runtime_base="", admission=""):
        def unique(pairs):
            require(len(dict(pairs)) == len(pairs))
            return dict(pairs)

        cfg = json.loads(raw, object_pairs_hook=unique)
        require(set(cfg) == {"usageDigest", "version"})
        require(re.fullmatch("[0-9a-f]{64}", cfg["usageDigest"]) and cfg["usageDigest"] != target)
        require(re.fullmatch("[0-9a-f]{32}", cfg["version"]))
        require(bool(dispatch_pin) == (stage in mcp.DISPATCH and stage not in mcp.NATIVE_UI))
        require(bool(native_base) == (stage in mcp.NATIVE_UI))
        require(bool(mcp_desired) == (stage in mcp.CONFIG_STAGES))
        self.python_profile = python_profile(stage, target, runtime_base)
        require(bool(runtime_target) == (stage in mcp.FULL_WEB_SEARCH or self.python_profile))
        require(not runtime_base or stage in (*mcp.CONFIG_STAGES, *mcp.PERSONAL_FILES, *mcp.VISION, *mcp.PYTHON_UI, *mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI))
        require(stage not in (*mcp.PERSONAL_FILES, *mcp.VISION, *mcp.PYTHON_UI, *mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI) or runtime_base)
        self.file_profile = stage in (*mcp.PERSONAL_FILES, *mcp.VISION, *mcp.PYTHON_UI, *mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI) or (
            stage in mcp.CONFIG_STAGES and bool(runtime_base) and target != FULL_ACCOUNT_BASE)
        self.vision_config = stage in mcp.CONFIG_STAGES and self.file_profile and target != FILES_ACCOUNT_BASE
        self.automations = stage in mcp.AUTOMATION_UI or stage in mcp.CONFIG_STAGES and bool(admission)
        require(self.automations == bool(admission))
        if self.automations:
            require(self.python_profile and re.fullmatch("[0-9a-f]{32}", admission))
            self.admission = dict(name=ADMISSION_ENV["secretRef"], identity=files.identity(sub, "caller-webui"),
                                  keyVaultUrl=ADMISSION_VAULT + admission)
        self.subagent_profile = self.automations or stage in mcp.SUBAGENT_UI or (
            stage in mcp.CONFIG_STAGES and self.python_profile and target != PYTHON_ACCOUNT_BASE)
        self.caller = files.identity(sub, "caller-webui").lower()
        for pin in (runtime_target, runtime_base):
            if pin:
                require(re.fullmatch("[0-9a-f]{64}", pin) and pin != ui.BASELINE["chat"])
        dispatch_pin = native_base or dispatch_pin
        self.stage, self.target, self.dispatch_pin = stage, target, dispatch_pin
        self.account_base = dispatch_pin
        self.source, self.destination = STATES[stage]
        self.api = target
        self.chat_before = self.chat_after = runtime_base or ui.BASELINE["chat"]
        self.usage = cfg["usageDigest"]
        self.before = target if self.source == "bound" else self.usage
        self.after = target if self.destination == "bound" else self.usage
        require(bool(mcp_pins) == (stage in mcp.STATES))
        self.mcp = (mcp.ConfigChange(stage, sub, target, mcp_pins, mcp_desired) if mcp_desired else
                    mcp.Binding(stage, sub, target, mcp_pins) if mcp_pins else None)
        if self.mcp:
            require(target not in (BOUND_IMAGE, HISTORY_IMAGE, SESSION_IMAGE, VIEW_IMAGE))
            self.api = BOUND_IMAGE
            self.before, self.after = self.mcp.before, self.mcp.after
            if dispatch_pin:
                require(re.fullmatch("[0-9a-f]{64}", dispatch_pin))
                require(dispatch_pin not in (target, self.usage, BOUND_IMAGE, HISTORY_IMAGE,
                                             SESSION_IMAGE, VIEW_IMAGE, mcp.BASE))
                # API first. WebUI always requires the new API. Returning the
                # API to its baseline always requires the prior WebUI.
                api_step = mcp.DISPATCH[stage] == "inference"
                base = BOUND_IMAGE if api_step else dispatch_pin
                self.before, self.after = (target, base) if stage.endswith("-rollback") else (base, target)
                self.api = self.before if api_step else target
                if stage in mcp.PERSONAL:
                    require(target != PERSONAL_BASE and dispatch_pin != PERSONAL_BASE)
                    self.api = PERSONAL_BASE
                    self.before, self.after = ((target, PERSONAL_BASE) if stage.endswith("-rollback")
                                               else (PERSONAL_BASE, target))
                if stage in mcp.NATIVE:
                    require(target not in (PERSONAL_BASE, NATIVE_ACCOUNT_BASE))
                    self.account_base = NATIVE_ACCOUNT_BASE
                    base = PERSONAL_BASE if api_step else NATIVE_ACCOUNT_BASE
                    self.before, self.after = ((target, base) if stage.endswith("-rollback")
                                               else (base, target))
                    self.api = self.before if api_step else target
                if stage in mcp.NATIVE_UI:
                    require(native_base not in (PERSONAL_BASE, NATIVE_ACCOUNT_BASE))
                    self.api = native_base
                if stage in (*mcp.MEMORY_DEFAULT, *mcp.BRANDING):
                    base = INTEGRATED_ACCOUNT_BASE if stage in mcp.MEMORY_DEFAULT else MEMORY_ACCOUNT_BASE
                    require(target not in (base, PERSONAL_BASE, NATIVE_ACCOUNT_BASE) and native_base != base)
                    self.account_base = base
                    self.before, self.after = ((target, base) if stage.endswith("-rollback") else (base, target))
                if stage in mcp.FULL_WEB_SEARCH:
                    require(target != BRANDING_ACCOUNT_BASE and native_base != BRANDING_ACCOUNT_BASE)
                    self.account_base = BRANDING_ACCOUNT_BASE
                    self.before, self.after = ((target, BRANDING_ACCOUNT_BASE) if stage.endswith("-rollback")
                                               else (BRANDING_ACCOUNT_BASE, target))
                    self.chat_before, self.chat_after = ((runtime_target, ui.BASELINE["chat"]) if stage.endswith("-rollback")
                                                         else (ui.BASELINE["chat"], runtime_target))
                if stage in mcp.PERSONAL_FILES:
                    require(re.fullmatch("[0-9a-f]{64}", FULL_ACCOUNT_BASE))
                    require(FULL_ACCOUNT_BASE not in (target, native_base, runtime_base))
                    self.account_base = FULL_ACCOUNT_BASE
                    self.before, self.after = ((target, FULL_ACCOUNT_BASE) if stage.endswith("-rollback")
                                               else (FULL_ACCOUNT_BASE, target))
                if stage in mcp.VISION or self.vision_config or self.python_profile:
                    require(re.fullmatch("[0-9a-f]{64}", FILES_ACCOUNT_BASE))
                    prior = {PERSONAL_BASE, NATIVE_ACCOUNT_BASE, INTEGRATED_ACCOUNT_BASE,
                             MEMORY_ACCOUNT_BASE, BRANDING_ACCOUNT_BASE, FULL_ACCOUNT_BASE}
                    pins = {FILES_ACCOUNT_BASE, native_base, runtime_base, target}
                    require(len(pins) == 4 and prior.isdisjoint(pins))
                    self.account_base = FILES_ACCOUNT_BASE
                    base = native_base if api_step else FILES_ACCOUNT_BASE
                    self.before, self.after = ((target, base) if stage.endswith("-rollback") else (base, target))
                    # The inference and account images are the same artifact.
                    # Keep #42 pinned for rollback. Config-only must first
                    # verify both running images against the P2B receipt.
                    self.api = self.before if api_step else target
                if self.python_profile:
                    require(re.fullmatch("[0-9a-f]{64}", VISION_IMAGE))
                    require(re.fullmatch("[0-9a-f]{64}", PYTHON_RUNTIME) and PYTHON_RUNTIME != ui.BASELINE["chat"])
                    images = {FILES_ACCOUNT_BASE, native_base, PYTHON_RUNTIME, VISION_IMAGE, target, runtime_target}
                    require(len(images) == 6 and prior.isdisjoint(images))
                    self.api = VISION_IMAGE
                    self.account_base, chat_base = VISION_IMAGE, PYTHON_RUNTIME
                    if self.subagent_profile:
                        # #51 deployed both account and patched full chat. P4
                        # must never restore the historical #47 runtime.
                        require(re.fullmatch("[0-9a-f]{64}", PYTHON_ACCOUNT_BASE))
                        require(re.fullmatch("[0-9a-f]{64}", PYTHON_CHAT_BASE) and PYTHON_CHAT_BASE != ui.BASELINE["chat"])
                        sources = {PYTHON_ACCOUNT_BASE, PYTHON_CHAT_BASE}
                        require(len(sources) == 2 and sources.isdisjoint(images | prior))
                        self.account_base, chat_base = PYTHON_ACCOUNT_BASE, PYTHON_CHAT_BASE
                        if self.automations:
                            baseline = {SUBAGENT_ACCOUNT_BASE, SUBAGENT_CHAT_BASE}
                            require(all(re.fullmatch("[0-9a-f]{64}", v) for v in baseline))
                            require(len(baseline) == 2 and ui.BASELINE["chat"] not in baseline)
                            require(baseline.isdisjoint(images | prior | sources))
                            self.account_base, chat_base = SUBAGENT_ACCOUNT_BASE, SUBAGENT_CHAT_BASE
                    if stage in mcp.CONFIG_STAGES:
                        require(runtime_base == runtime_target)
                        if not self.subagent_profile:
                            require((target, runtime_target) == (PYTHON_ACCOUNT_BASE, PYTHON_CHAT_BASE))
                        self.chat_before = self.chat_after = runtime_target
                    elif stage == mcp.AUTOMATION_CLEANUP:
                        require(runtime_base == chat_base)
                        self.chat_before = self.chat_after = chat_base
                    elif stage.endswith("-rollback"):
                        # Permit recovery before the protected pin is advanced.
                        # The live source must still match the full receipt.
                        require(runtime_base in (chat_base, runtime_target))
                        self.chat_before, self.chat_after = runtime_target, chat_base
                    else:
                        require(runtime_base == chat_base)
                        self.chat_before, self.chat_after = chat_base, runtime_target
                    self.before, self.after = ((target, self.account_base) if stage.endswith("-rollback")
                                               else (self.account_base, target))
                if stage == mcp.AUTOMATION_CLEANUP:
                    self.before = self.after = self.account_base
                if stage in mcp.CONFIG_STAGES:
                    self.before = self.after = target
        elif stage in (REFRESH, REVERT, *IMAGE_ONLY):
            base = BOUND_IMAGE
            if stage in (SESSION, UNDO_SESSION):
                base = HISTORY_IMAGE
            elif stage in (VIEW, UNDO_VIEW):
                base = SESSION_IMAGE
            elif stage in (SOUL, UNDO_SOUL):
                base = VIEW_IMAGE
            require(target not in (BOUND_IMAGE, base))
            self.api = BOUND_IMAGE
            if stage in (REFRESH, SESSION, VIEW, SOUL):
                self.before = base
            else:
                self.after = base
        self.secret = dict(name=ENV["secretRef"], identity=files.identity(sub, "caller-webui"),
                           keyVaultUrl=files.VAULT + "hhc-webui-worker-token/" + cfg["version"])

    def chat_digest(self, after):
        return self.chat_after if after else self.chat_before

    def project(self, app, after):
        """Strip only the expected delta before the full P1 checks."""
        state = self.destination if after else self.source
        projected = deepcopy(app)
        p = projected["properties"]
        if self.automations:
            attached = self.stage in mcp.CONFIG_STAGES or (
                self.stage != mcp.AUTOMATION_CLEANUP and after != self.stage.endswith("-rollback"))
            automation_env(projected, attached, False)
            entries = p["configuration"]["secrets"]
            actual = files.index(entries)
            if attached or self.stage == mcp.AUTOMATION_UI[1] or self.stage == mcp.AUTOMATION_CLEANUP and not after:
                mcp.remove_ref(entries, actual, self.admission)
            require(self.admission["name"] not in json.dumps(entries))
        if self.stage in (*mcp.NATIVE, *mcp.NATIVE_UI):
            chat = files.index(p["template"]["containers"])["chat"]
            mode = files.index(chat["env"])[MODE]
            native = self.stage in mcp.NATIVE_UI or (
                mcp.DISPATCH[self.stage] == "webui" and after != self.stage.endswith("-rollback"))
            require(mode == dict(name=MODE, value=compact({"function_calling": "native" if native else "legacy"})))
            if self.stage in mcp.INTEGRATED:
                native_env(chat, after != self.stage.endswith("-rollback"), False)
            if self.stage in mcp.MEMORY_DEFAULT:
                native_env(chat, True, False, memory_default=after != self.stage.endswith("-rollback"))
            if self.stage in mcp.BRANDING:
                native_env(chat, True, False, memory_default=True)
            if self.stage in mcp.FULL_WEB_SEARCH:
                full_search_env(chat, after != self.stage.endswith("-rollback"), False)
                native_env(chat, True, False, memory_default=True)
            if self.stage in (*mcp.PERSONAL_FILES, *mcp.VISION, *mcp.PYTHON_UI, *mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI):
                forward = after != self.stage.endswith("-rollback")
                if self.stage in (*mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI):
                    subagent_env(projected, self.automations or forward, False)
                    browser_python_env(chat, True, False)
                    vision_env(chat, True, False)
                if self.stage in mcp.PYTHON_UI:
                    browser_python_env(chat, forward, False)
                    vision_env(chat, True, False)
                if self.stage in mcp.VISION:
                    vision_env(chat, self.stage in mcp.VISION_UI and forward, False)
                personal_files_env(projected, self.caller, self.stage in (*mcp.VISION, *mcp.PYTHON_UI, *mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI) or forward, False)
                full_search_env(chat, True, False)
                native_env(chat, True, False, memory_default=True)
            if self.stage in mcp.CONFIG_STAGES:
                if self.subagent_profile:
                    subagent_env(projected, True, False)
                if self.python_profile:
                    browser_python_env(chat, True, False)
                if self.vision_config:
                    vision_env(chat, True, False)
                if self.file_profile:
                    personal_files_env(projected, self.caller, True, False)
                # Config-only changes must preserve the exact active interface default.
                full = self.chat_digest(after) != ui.BASELINE["chat"]
                full_search_env(chat, full, False)
                memory = files.index(chat["env"]).get(INTERFACE, {}).get("value")
                require(memory == MEMORY_ON if full else memory in (MEMORY_OFF, MEMORY_ON))
                native_env(chat, True, False, memory_default=memory == MEMORY_ON)
        if self.mcp:
            self.mcp.project(projected, after)
        if self.mcp or self.stage in (REFRESH, REVERT, *IMAGE_ONLY):
            chat = files.index(p["template"]["containers"])["chat"]
            env = files.index(chat["env"])
            enabled = self.mcp is not None or self.stage in IMAGE_ONLY or after == (self.stage == REFRESH)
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

    def patch(self, app):
        if self.stage in mcp.CONFIG_STAGES:
            return self.mcp.patch(app)
        if self.stage == mcp.AUTOMATION_CLEANUP:
            refs = app["properties"]["configuration"]["secrets"]
            mcp.remove_ref(refs, files.index(refs), self.admission)
            return {"properties": {"configuration": {"secrets": refs}}}
        if self.dispatch_pin:
            template = app["properties"]["template"]
            name = "inference" if mcp.DISPATCH[self.stage] == "inference" else "account"
            files.index(template["containers"])[name]["image"] = ui.image(name, self.after)
            if self.stage in mcp.NATIVE and name == "account":
                mode = "legacy" if self.stage.endswith("-rollback") else "native"
                chat = files.index(template["containers"])["chat"]
                files.index(chat["env"])[MODE]["value"] = json.dumps({"function_calling":mode},separators=(",",":"))
            if self.stage in mcp.INTEGRATED:
                chat = files.index(template["containers"])["chat"]
                rollback = self.stage.endswith("-rollback")
                native_env(chat, rollback, not rollback)
            if self.stage in mcp.MEMORY_DEFAULT:
                chat = files.index(template["containers"])["chat"]
                files.index(chat["env"])[INTERFACE]["value"] = MEMORY_OFF if self.stage.endswith("-rollback") else MEMORY_ON
            if self.stage in mcp.FULL_WEB_SEARCH:
                chat = files.index(template["containers"])["chat"]
                chat["image"] = ui.image("chat", self.chat_after)
                rollback = self.stage.endswith("-rollback")
                full_search_env(chat, rollback, not rollback)
            if self.stage in mcp.PERSONAL_FILES:
                rollback = self.stage.endswith("-rollback")
                personal_files_env(app, self.caller, rollback, not rollback)
            if self.stage in (*mcp.PYTHON_UI, *mcp.SUBAGENT_UI, *mcp.AUTOMATION_UI):
                rollback = self.stage.endswith("-rollback")
                chat = files.index(template["containers"])["chat"]
                chat["image"] = ui.image("chat", self.chat_after)
                if self.stage in mcp.AUTOMATION_UI:
                    automation_env(app, rollback, not rollback)
                    if not rollback:
                        refs = app["properties"]["configuration"]["secrets"]
                        refs.append(self.admission.copy())
                        return {"properties": {"template": template, "configuration": {"secrets": refs}}}
                elif self.stage in mcp.SUBAGENT_UI:
                    subagent_env(app, rollback, not rollback)
                else:
                    browser_python_env(chat, rollback, not rollback)
            if self.stage in mcp.VISION_UI:
                rollback = self.stage.endswith("-rollback")
                vision_env(files.index(template["containers"])["chat"], rollback, not rollback)
            return {"properties": {"template": template}}
        if self.mcp:
            return self.mcp.patch(app)
        return {"properties": self.delta(app)}

    def delta(self, app):
        p = app["properties"]
        secrets = p["configuration"]["secrets"]
        if self.destination == "off":
            secrets.remove(files.index(secrets)[self.secret["name"]])
            return {"configuration": {"secrets": secrets}}
        account = files.index(p["template"]["containers"])["account"]
        account["image"] = ui.image("account", self.after)
        change = {"template": p["template"]}
        if self.stage in IMAGE_ONLY:
            return change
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
