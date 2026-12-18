"""Offline checks for both Bicep outputs. Inputs contain no parameter values."""
import json
import re
import sys
from pathlib import Path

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
api=main["resources"]["api"]
assert "activate" in api["condition"]
assert api["properties"]["configuration"]["ingress"] == dict(external=False,allowInsecure=False,targetPort=8080,transport="http")
assert api["properties"]["template"]["scale"]["maxReplicas"] == 2
assert "AI_AZURE_API_KEY" not in str(main)
bindings={b["env"]:b["uri"] for b in main["variables"]["bindings"]}
assert set(bindings)=={"AI_DATABASE_URL","AI_OPENAI_API_KEY","AI_OPENAI_PROXY_URL"}|{"AI_"+k+"_TOKEN" for k in ["WEBUI","LINE","CMS","PDF","ASSISTANT","EVAL","EMBEDDING"]}
assert "hhc-line-harness-openai-key/" in bindings["AI_OPENAI_API_KEY"]
assert "hhc-line-harness-openai-proxy/" in bindings["AI_OPENAI_PROXY_URL"]
assert all("parameters('versions')" in b for b in bindings.values())
job=main["resources"]["migrate"]["properties"]
assert job["configuration"]["triggerType"]=="Manual"
assert len(job["configuration"]["secrets"])==1 and "migrate-database-url/" in job["configuration"]["secrets"][0]["keyVaultUrl"]
assert job["template"]["containers"][0]["args"]==["migrate"]

app=ui["resources"]["webui"]["properties"]
assert "ingress" not in app["configuration"] and app["template"]["scale"]==dict(minReplicas=1,maxReplicas=1)
assert "AllowFunnel" not in str(ui) and "127.0.0.1:8081" in str(ui)
assert "hhc-line-harness-openai" not in str(ui) and "AI_AZURE" not in str(ui)
assert ui["parameters"]["admission"]["defaultValue"]=="bootstrap"
assert ui["parameters"]["documents"]["nullable"] is True
secrets=app["configuration"]["secrets"]
containers=app["template"]["containers"]
assert "baseSecrets" in secrets and "hhc-webui-document-key" in secrets and "keyVersion" in secrets
assert "workerDigest" in containers and "scannerDigest" in containers
assert containers.count("@sha256:") == containers.count("'image', format(") == 5
assert containers.count("if(equals(parameters('documents'), null()), createArray()") == 2
for slot in ui["variables"]["baseSecrets"]:
    if slot["name"]=="routing":
        assert slot["value"]=="[string(variables('serve'))]"
    else:
        assert "value" not in slot and "parameters('versions')" in slot["keyVaultUrl"]
# Bicep inlines both conditional arrays because the environment references
# live resources. Verify literal values and exact secret ownership per image.
parts=re.split(r"createObject\('name', '([^']+)', 'image', ",containers)
assert parts[1::2] == ["tailnet","account","chat","document-worker","scanner"]
env={}
refs={"account":{"oidc","chat","document-key"},"chat":{"database","session"},
      "tailnet":{"tailnet"},"document-worker":set(),"scanner":set()}
for name,body in zip(parts[1::2],parts[2::2]):
    assert body.count("'secretRef'")==len(refs[name])
    assert set(re.findall(r"'secretRef', '([^']+)'",body))==refs[name]
    env[name]={k:{"value":v} for k,v in re.findall(r"'name', '([^']+)', 'value', '([^']*)'",body)}
assert "'DOCUMENT_DATA_KEY', 'secretRef', 'document-key'" in parts[4]
assert "'DOCUMENT_STORAGE', 'value', parameters('documents').storage" in parts[4]
assert env["chat"]["USER_PERMISSIONS_CHAT_FILE_UPLOAD"]["value"]=="false"
assert env["chat"]["OPENAI_API_BASE_URLS"]["value"]=="http://127.0.0.1:8082"
assert env["chat"]["OPENAI_API_KEYS"]["value"]=="local-only"
for k in ("ENABLE_TETHER","USER_PERMISSIONS_FEATURES_TETHER","ENABLE_DIRECT_CONNECTIONS","ENABLE_LOGIN_FORM","ENABLE_SIGNUP","ENABLE_INITIAL_ADMIN_SIGNUP","ENABLE_API_KEYS","ENABLE_OLLAMA_API","ENABLE_PLUGINS","ENABLE_PERSISTENT_CONFIG","ENABLE_WEBSOCKET_SUPPORT"):
    assert env["chat"][k]["value"]=="false"
assert env["chat"]["WEBUI_AUTH_TRUSTED_ROLE_HEADER"]["value"]=="X-Staff-Role"
assert env["chat"]["WEBUI_AUTH_TRUSTED_EMAIL_HEADER"]["value"]=="X-Staff-Email"
print("Private inference, migration, login and UI boundaries verified")
