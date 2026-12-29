"""Synthetic P4A -> official -> rollback. All management calls are mocked."""
from copy import deepcopy
from contextlib import redirect_stdout
import io
import json
import os
import unittest
from unittest.mock import patch

import native_rollout as n
import test_usage_release as prior

SUB = prior.SUB
IMAGES = {"api": "b9"*32, "webui": "bc"*32, "documents": "d1"*32}


def container(apps, kind, name):
    return n.files.index(apps[kind]["properties"]["template"]["containers"])[name]


class Native(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # Capture the reviewed P4A profile from the existing offline release
        # exercise, then fill in the original Bicep fields unused by that test.
        f = prior.Usage()
        f.setUp()
        cls.addClassCleanup(f.doCleanups)
        pin = patch.object(n.nas, 'PREFIX_HASH', prior.service.sha(f.bindings[1]['prefix']))
        pin.start()
        cls.addClassCleanup(pin.stop)

        def capture(env, account_target="", **kwargs):
            if account_target == "73"*32:
                cls.base, cls.protected = deepcopy(f.apps), env.copy()

        f.config_roundtrip = capture
        f.test_enforce_preview_and_exact_execution()
        cls.protected.update(NATIVE_BASE="3"*64, WORKER_BINDING=json.dumps(dict(
            usageDigest=n.usage.USAGE, version=json.loads(cls.protected["WORKER_BINDING"])["version"])),
            NATIVE_OFFICIAL_PINS=json.dumps({k: str(i)*32 for i,k in enumerate(n.SECRETS)}))
        apps = cls.base
        ai = apps["inference"]
        ai["properties"]["configuration"]["ingress"]["fqdn"] = n.HOST
        ai["identity"] = dict(type="UserAssigned", userAssignedIdentities={n.files.identity(SUB,"runtime"):prior.MCP_IDS})
        account = container(apps,"webui","account")
        account["env"].append(dict(name="ACCOUNT_CLIENT_SECRET",secretRef="oidc"))
        n.files.index(account["env"])["HHC_AI_URL"]["value"] = "https://" + n.HOST
        chat = container(apps,"webui","chat")
        seen = n.files.index(chat["env"])
        for key, value in {**n.REQUIRED, **n.OLD_VALUES}.items():
            if key not in seen:
                chat["env"].append(dict(name=key, value=value))
        chat["env"].extend([dict(name="DATABASE_URL", secretRef="database"), dict(name="WEBUI_SECRET_KEY",secretRef="session")])
        for c, pin in [(account, n.ACCOUNT), (chat, n.CHAT), (container(apps, "inference","inference"), n.API)]:
            c["image"] = n.ui.image(c["name"],pin)

    def setUp(self):
        self.apps = deepcopy(self.base)

    def release(self, stage, **env):
        return n.Release(dict(self.protected, STAGE="native-official-"+stage, **env), IMAGES)

    def advance(self, stage):
        r = self.release(stage)
        original = deepcopy(self.apps)
        digest, body, next_apps = r.preview(self.apps)
        self.assertEqual(self.apps,original)
        self.assertEqual(digest,r.preview(self.apps)[0])
        with self.assertRaises(ValueError):
            r.preview(next_apps)
        app = self.apps[r.kind]["properties"]
        delta = body["properties"]
        app["template"] = delta["template"]
        app["configuration"].update(delta.get("configuration",{}))
        self.assertEqual(self.apps,next_apps)
        return delta

    def test_exact_roundtrip(self):
        with self.assertRaises(ValueError):
            self.advance("webui")
        self.assertEqual(len(self.advance("inference")["configuration"]["secrets"]),4)
        self.advance("webui")
        self.assertNotIn("ACCOUNT_CLIENT_SECRET",n.files.index(container(self.apps,"webui","account")["env"]))
        chat = n.files.index(container(self.apps,"webui","chat")["env"])
        self.assertEqual(json.loads(chat["OPENAI_API_CONFIGS"]["value"]),
                         {"0": dict(auth_type="system_oauth",model_ids=n.ALIASES)})
        self.assertEqual(chat["EMBEDDING_OPENAI_API_KEY"]["secretRef"],"native-embedding")
        self.assertFalse({"OPENAI_API_KEYS","WEBUI_AUTH_TRUSTED_EMAIL_HEADER","WEBUI_AUTH_TRUSTED_ROLE_HEADER"} & chat.keys())
        self.assertEqual(json.loads(chat["TOOL_SERVER_CONNECTIONS"]["value"])[0]["auth_type"],"system_oauth")
        self.assertEqual(chat["OAUTH_EMAIL_CLAIM"]["value"],"hhc_webui_email")
        self.assertEqual(chat["ENABLE_PASSWORD_AUTH"]["value"],"false")
        self.assertEqual(chat["HOST"]["value"],"127.0.0.1")
        self.assertEqual(chat["PORT"]["value"],"8080")
        self.assertEqual(chat["ENABLE_AUTOMATION_WEBHOOKS"]["value"],"false")
        self.assertEqual(chat["ENABLE_CODE_EXECUTION"]["value"],"false")
        with self.assertRaises(ValueError):
            self.advance("inference-rollback")
        self.assertEqual(set(self.advance("webui-rollback")),{"template"})
        self.assertEqual(set(self.advance("inference-rollback")),{"template"})
        stripped = deepcopy(self.apps)
        for app in stripped.values():
            cfg = app["properties"]["configuration"]
            cfg["secrets"] = [v for v in cfg["secrets"] if v["name"] not in n.SECRETS]
        self.assertEqual(stripped,self.base)
        self.assertEqual(set(self.advance("inference")),{"template"})
        self.assertEqual(set(self.advance("webui")),{"template"})

    def test_reject_drift(self):
        for invalid in ("{}", '{"native-identity":"pin","native-identity":"pin"}',self.protected["NATIVE_OFFICIAL_PINS"].replace("0"*32,"latest")):
            with self.assertRaises(ValueError):
                self.release("inference", NATIVE_OFFICIAL_PINS=invalid)
        self.advance("inference")
        self.advance("webui")
        r = self.release("webui-rollback")
        for kind,name,keys in [
            ("webui","chat",["OPENAI_API_CONFIGS","OAUTH_EMAIL_CLAIM","OAUTH_ADMIN_ROLES","WEBUI_AUTH",
                              "ENABLE_AUTOMATION_WEBHOOKS","TOOL_SERVER_CONNECTIONS","AZURE_STORAGE_CONTAINER_NAME",
                              "DEFAULT_MODEL_METADATA","ENABLE_CODE_EXECUTION","EMBEDDING_OPENAI_API_KEY","SCIM_TOKEN"]),
            ("inference","inference",["AI_AZURE_MONTHLY_MICROS","AI_WEBUI_NATIVE_TOKEN"]),
            ("webui","account",["WEBUI_MCP_NATIVE_OIDC","HHC_WORKER_TOKEN"])]:
            items = n.files.index(container(self.apps,kind,name)["env"])
            for key in keys:
                with self.subTest(key=key),patch.dict(items[key],value="unexpected"),self.assertRaises(ValueError):
                    r.preview(self.apps)
        doc = container(self.apps,"webui","document-worker")
        with patch.dict(doc,env=[dict(name="OTHER",secretRef="native-identity")]),self.assertRaises(ValueError):
            r.preview(self.apps)
        cfg = self.apps["webui"]["properties"]["configuration"]
        with patch.dict(cfg["ingress"],external=True),self.assertRaises(ValueError):
            r.preview(self.apps)
        with patch.dict(cfg["secrets"][-1],identity="wrong"),self.assertRaises(ValueError):
            r.preview(self.apps)

    def test_review_receipt(self):
        def read(sub,kind,path=""):
            app = self.apps[kind]
            if path:
                return dict(properties=dict(active=True,healthState="Healthy",trafficWeight=100,
                                            template=deepcopy(app["properties"]["template"])))
            return deepcopy(app)

        def az(*args):
            if args[0]=="account":
                return {"id":SUB}
            self.assertEqual(args[0],"identity")
            role=args[args.index("--name")+1].removeprefix("hhc-ai-api-")
            ids={"runtime":prior.MCP_IDS,"caller-webui":prior.CALLER_IDS,"webui-mcp":prior.MCP_IDS,
                 "nas-files":json.loads(self.protected["NAS_BINDING"])}[role]
            return dict(id=n.files.identity(SUB,role),**ids)

        def apply(url,body):
            self.assertEqual(url,n.url(SUB,"inference"))
            p = self.apps["inference"]["properties"]
            p["template"] = body["properties"]["template"]
            p["configuration"].update(body["properties"]["configuration"])
            p["latestReadyRevisionName"] = p["latestRevisionName"] = "hhc-ai-api--next"

        receipt = "\n".join(n.ui.image(k,IMAGES[n.ui.KINDS[k]]) for k in ("account","document-worker","chat"))
        with patch.dict(os.environ,dict(self.protected,STAGE="native-official-inference",REVIEWED="")), \
             patch.object(n,"read",read),patch.object(n.b,"az",az),patch.object(n.files,"patch",side_effect=apply) as write,\
             patch.object(n.Path,"read_text",lambda p:prior.SHA if p.name=="revision" else receipt),\
             redirect_stdout(io.StringIO()) as out:
            n.main()
            digest = out.getvalue().strip().split()[-1]
            self.assertRegex(digest,"^[0-9a-f]{64}$")
            os.environ["REVIEWED"] = "0"*64
            with self.assertRaises(ValueError):
                n.main()
            write.assert_not_called()
            os.environ["REVIEWED"] = digest
            n.main()
            write.assert_called_once()


if __name__ == "__main__":
    unittest.main()
