"""Offline checks for both Bicep outputs. Inputs contain no parameter values."""
import json
import re
import sys
from pathlib import Path
from worker_release import NATIVE_BASE_ENV, NATIVE_INTEGRATED_ENV, FULL_SEARCH_BASE_ENV, FULL_SEARCH_ENV

def read(filename):
    return json.loads(Path(filename).read_text())

main, ui = map(read, sys.argv[1:])
for template in (main,ui):
    assert template["definitions"]["pin"]["minLength"] == template["definitions"]["pin"]["maxLength"] == 32
    assert template["definitions"]["sha"]["minLength"] == template["definitions"]["sha"]["maxLength"] == 64
    assert "outputs" not in template or not template["outputs"]
    for resource in template["resources"].values():
        if resource.get("existing"):
            continue
        assert resource["identity"]["type"] == "UserAssigned"
        assert len(resource["identity"]["userAssignedIdentities"]) == 1
        if template is ui:
            continue  # Checked below as ARM concat expressions.
        for container in resource["properties"]["template"]["containers"]:
            assert "@sha256:" in (template["variables"]["image"] if container["image"] == "[variables('image')]" else container["image"])

assert main["parameters"]["activate"]["defaultValue"] is False
assert main["variables"]["openAIAllowance"] == 10_000_000
assert main["variables"]["azureAllowance"] == 5_000_000
api=main["resources"]["api"]
assert "activate" in api["condition"]
assert main["parameters"]["budgetJson"]["defaultValue"] == ""
inference_env = api["properties"]["template"]["containers"][0]["env"]
assert "if(empty(parameters('budgetJson')), createArray(), createArray(createObject('name', 'AI_BUDGET_JSON', 'value', parameters('budgetJson'))))" in inference_env
assert str(main).count("AI_BUDGET_JSON") == 1 and "AI_BUDGET_JSON" not in str(ui)
assert api["properties"]["configuration"]["ingress"] == dict(external=False,allowInsecure=False,targetPort=8080,transport="http")
assert api["properties"]["template"]["scale"]["maxReplicas"] == 2
assert "AI_AZURE_API_KEY" not in str(main)
bindings={b["env"]:b["uri"] for b in main["variables"]["bindings"]}
assert set(bindings)=={"AI_DATABASE_URL","AI_OPENAI_API_KEY","AI_OPENAI_PROXY_URL"}|{"AI_"+k+"_TOKEN" for k in ["WEBUI","LINE","CMS","PDF","ASSISTANT","EVAL","EMBEDDING"]}
assert "hhc-line-harness-openai-key/" in bindings["AI_OPENAI_API_KEY"]
assert "hhc-line-harness-openai-proxy/" in bindings["AI_OPENAI_PROXY_URL"]
assert all("parameters('versions')" in b for b in bindings.values())
assert main["resources"]["migrate"]["condition"]=="[not(parameters('activate'))]"
job=main["resources"]["migrate"]["properties"]
assert job["configuration"]["triggerType"]=="Manual"
assert len(job["configuration"]["secrets"])==1 and "migrate-database-url/" in job["configuration"]["secrets"][0]["keyVaultUrl"]
assert job["template"]["containers"][0]["args"]==["migrate"]

app=ui["resources"]["webui"]["properties"]
assert app["configuration"]["ingress"] == dict(external=False,allowInsecure=False,targetPort=8081,transport="http")
assert app["template"]["scale"]==dict(minReplicas=1,maxReplicas=1)
assert "https://ai.alive.org.tw" in str(ui) and not re.search("tailnet|tailscale|clamd|scanner",str(ui),re.I)
assert "hhc-line-harness-openai" not in str(ui) and "AI_AZURE" not in str(ui)
assert ui["parameters"]["admission"]["defaultValue"]=="bootstrap"
assert ui["parameters"]["documents"]["nullable"] is True
secrets=app["configuration"]["secrets"]
containers=app["template"]["containers"]
assert "baseSecrets" in secrets and "hhc-webui-document-key" in secrets and "keyVersion" in secrets
assert "workerDigest" in containers
assert "/hhc-ai-webui@sha256:" in containers
assert containers.count("@sha256:") == containers.count("'image', format(") == 3
assert containers.count("if(equals(parameters('documents'), null()), createArray()") == 2
for slot in ui["variables"]["baseSecrets"]:
    assert "value" not in slot and "parameters('versions')" in slot["keyVaultUrl"]
# Bicep inlines both conditional arrays because the environment references
# live resources. Verify literal values and exact secret ownership per image.
parts=re.split(r"createObject\('name', '([^']+)', 'image', ",containers)
assert parts[1::2] == ["account","chat","document-worker"]
env={}
refs={"account":{"oidc","chat","document-key"},"chat":{"database","session"},
      "document-worker":set()}
for name,body in zip(parts[1::2],parts[2::2]):
    assert body.count("'secretRef'")==len(refs[name])
    assert set(re.findall(r"'secretRef', '([^']+)'",body))==refs[name]
    env[name]={k:{"value":v} for k,v in re.findall(r"'name', '([^']+)', 'value', '([^']*)'",body)}
assert "'DOCUMENT_DATA_KEY', 'secretRef', 'document-key'" in parts[2]
assert "'DOCUMENT_STORAGE', 'value', parameters('documents').storage" in parts[2]
assert env["chat"]["USER_PERMISSIONS_CHAT_FILE_UPLOAD"]["value"]=="false"
assert env["chat"]["OPENAI_API_BASE_URLS"]["value"]=="http://127.0.0.1:8082"
assert env["chat"]["OPENAI_API_KEYS"]["value"]=="local-only"
for k in ("ENABLE_CODE_EXECUTION","ENABLE_CODE_INTERPRETER","ENABLE_FUNCTIONS","ENABLE_TOOL_SERVERS","ENABLE_TOOLS","ENABLE_AUTOMATIONS","ENABLE_TETHER","USER_PERMISSIONS_FEATURES_TETHER","ENABLE_DIRECT_CONNECTIONS","ENABLE_LOGIN_FORM","ENABLE_SIGNUP","ENABLE_INITIAL_ADMIN_SIGNUP","ENABLE_API_KEYS","ENABLE_OLLAMA_API","ENABLE_PLUGINS","ENABLE_PERSISTENT_CONFIG","ENABLE_WEBSOCKET_SUPPORT"):
    assert env["chat"][k]["value"]=="false"
assert env["chat"]["WEBUI_AUTH_TRUSTED_ROLE_HEADER"]["value"]=="X-Staff-Role"
assert env["chat"]["WEBUI_AUTH_TRUSTED_EMAIL_HEADER"]["value"]=="X-Staff-Email"
# Bootstrap remains conservative. Native integrations are an explicit reviewed
# delta over the Phase 1 revision, never an implicit new deployment default.
for key in NATIVE_INTEGRATED_ENV:
    assert env["chat"].get(key) == ({"value": NATIVE_BASE_ENV[key]} if key in NATIVE_BASE_ENV else None)
assert env["chat"]["VECTOR_DB"]["value"] == "pgvector"
for key in FULL_SEARCH_ENV.keys() - {"VECTOR_DB", "DEFAULT_MODEL_METADATA"}:
    assert env["chat"].get(key) == ({"value": FULL_SEARCH_BASE_ENV[key]} if key in FULL_SEARCH_BASE_ENV else None)
assert env["chat"]["DEFAULT_MODEL_PARAMS"]["value"] == '{"function_calling":"native"}'
print("Private inference, migration, login and UI boundaries verified")
