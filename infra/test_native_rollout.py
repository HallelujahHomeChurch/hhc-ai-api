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
        for key, value in {**n.REQUIRED, **n.OLD_VALUES, **dict.fromkeys(n.BACKGROUND_TASK_NAMES,"false"),
                            "ENABLE_IMAGE_GENERATION":"false"}.items():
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

    def official_update(self, stage, **overrides):
        pins = {"inference": IMAGES["api"], "account": IMAGES["api"], "chat": IMAGES["webui"]}
        env = {**self.protected, "STAGE": "native-official-" + stage,
               "OFFICIAL_RELEASE_BASE": json.dumps(pins), **overrides}
        return n.OfficialUpdate(env, {"api": "d2"*32, "webui": "d3"*32, "documents": "d4"*32})

    def test_print_preview_only(self):
        self.advance("inference")
        self.advance("webui")
        release = self.official_update("print-preview")
        digest, body, installed = release.preview(self.apps)
        self.assertEqual(digest, release.preview(self.apps)[0])
        expected = deepcopy(self.apps)
        account = container(expected, "webui", "account")
        account["image"] = n.ui.image("account", "d2"*32)
        account["env"].append(n.PRINT_ENV)
        container(expected, "webui", "document-worker")["image"] = n.ui.image("document-worker", "d4"*32)
        self.assertEqual(expected, installed)
        self.assertEqual(body, {"properties": {"template": expected["webui"]["properties"]["template"]}})
        back = self.official_update("print-preview-rollback")
        self.assertEqual(back.preview(installed)[2], self.apps)
        pins = dict(release.base, account="d2"*32, documents="d4"*32)
        sharing = self.official_update("skill-sharing", OFFICIAL_RELEASE_BASE=json.dumps(pins))
        self.assertEqual(container(sharing.preview(installed)[2], "webui", "account"), account)
        doc = container(installed, "webui", "document-worker")
        with patch.dict(doc, image=n.ui.image("document-worker","88"*32)), self.assertRaises(ValueError):
            back.preview(installed)
        container(installed, "webui", "account")["env"].append(dict(name="PRINT_RELAY_IP", value="unexpected"))
        with self.assertRaises(ValueError):
            back.preview(installed)

    def test_document_consolidation_and_future_releases(self):
        self.advance("inference")
        self.advance("webui")
        account = container(self.apps, "webui", "account")
        account["resources"] = deepcopy(n.ACCOUNT_RESOURCES)
        container(self.apps, "webui", "chat")["resources"] = deepcopy(n.CHAT_RESOURCES)
        doc = container(self.apps, "webui", "document-worker")
        doc.clear()
        doc.update(n.legacy_document(n.ui.BASELINE["document-worker"]))
        pins = dict(inference=IMAGES["api"], account=IMAGES["api"], chat=IMAGES["webui"],
                    documents=n.ui.BASELINE["document-worker"])
        release = self.official_update("documents", OFFICIAL_RELEASE_BASE=json.dumps(pins))
        digest, body, installed = release.preview(self.apps)
        self.assertEqual(digest, release.preview(self.apps)[0])
        expected = deepcopy(self.apps)
        new = container(expected, "webui", "account")
        new.update(image=n.ui.image("account", "d2"*32), resources=n.DOCUMENT_RESOURCES)
        expected["webui"]["properties"]["template"]["containers"].remove(doc)
        self.assertEqual(installed, expected)
        self.assertEqual(body, {"properties": {"template": expected["webui"]["properties"]["template"]}})
        back = self.official_update("documents-rollback", OFFICIAL_RELEASE_BASE=json.dumps(pins))
        self.assertEqual(back.preview(installed)[2], self.apps)
        with patch.dict(doc, resources={"cpu": 1, "memory": "2Gi"}), self.assertRaises(ValueError):
            release.preview(self.apps)
        pins.update(account="d2"*32, documents_integrated=True)
        later = self.official_update("skill-sharing", OFFICIAL_RELEASE_BASE=json.dumps(pins))
        after = later.preview(installed)[2]
        self.assertEqual(after["inference"], self.apps["inference"])
        self.assertNotIn("document-worker", n.files.index(after["webui"]["properties"]["template"]["containers"]))
        with patch.dict(container(installed, "webui", "account"), resources=n.ACCOUNT_RESOURCES), self.assertRaises(ValueError):
            later.preview(installed)
        rev = {"properties": {"healthState": "Healthy", "active": True, "trafficWeight": 100,
                              "template": after["webui"]["properties"]["template"]}}
        n.ui.serving(rev, pins["account"], chat_digest=pins["chat"], document_digest="integrated")
        with self.assertRaises(ValueError):
            n.ui.serving(rev, pins["account"], chat_digest=pins["chat"], document_digest=pins["documents"])
        resize = self.official_update("resources", OFFICIAL_RELEASE_BASE=json.dumps(pins))
        resize_digest, body, compact = resize.preview(installed)
        self.assertEqual(resize_digest, resize.preview(installed)[0])
        expected = deepcopy(installed)
        for name in ("account", "chat"):
            container(expected, "webui", name)["resources"] = deepcopy(n.ACCOUNT_RESOURCES)
        self.assertEqual(compact, expected)
        self.assertEqual(body, {"properties": {"template": expected["webui"]["properties"]["template"]}})
        self.assertEqual(self.official_update("resources-rollback", OFFICIAL_RELEASE_BASE=json.dumps(pins)).preview(compact)[2], installed)
        compact_pins = dict(pins, compact_resources=True)
        self.check_print_pair(deepcopy(compact), compact_pins.copy())
        future = self.official_update("skill-sharing", OFFICIAL_RELEASE_BASE=json.dumps(compact_pins))
        updated = future.preview(compact)[2]
        for name in ("account", "chat"):
            self.assertEqual(container(updated, "webui", name)["resources"], n.ACCOUNT_RESOURCES)
        with patch.dict(container(compact, "webui", "chat"), resources=n.CHAT_RESOURCES), self.assertRaises(ValueError):
            future.preview(compact)
        refresh = self.official_update("chat-refresh", OFFICIAL_RELEASE_BASE=json.dumps(compact_pins))
        digest, body, refreshed = refresh.preview(updated)
        expected = deepcopy(updated)
        container(expected, "webui", "chat")["image"] = n.ui.image("chat", "d3"*32)
        self.assertEqual(digest, refresh.preview(updated)[0])
        self.assertEqual(refreshed, expected)
        self.assertEqual(body, {"properties": {"template": expected["webui"]["properties"]["template"]}})
        back = self.official_update("chat-refresh-rollback", OFFICIAL_RELEASE_BASE=json.dumps(compact_pins))
        self.assertEqual(back.preview(refreshed)[2], updated)
        def live_revision(sub, kind, path):
            return {"properties": {"healthState": "Healthy", "active": True, "trafficWeight": 100,
                                   "template": refreshed[kind]["properties"]["template"]}}
        with patch.object(n, "read", live_revision):
            refresh.active(refreshed, n.NATIVE, account_digest=compact_pins["account"],
                           inference_digest=compact_pins["inference"], documents_digest="integrated",
                           chat_digest=refresh.chat_after)
            with self.assertRaises(ValueError):
                refresh.active(refreshed, n.NATIVE, account_digest=compact_pins["account"],
                               inference_digest=compact_pins["inference"], documents_digest="integrated",
                               chat_digest=refresh.chat_before)
        with self.assertRaises(ValueError):
            refresh.preview(refreshed)
        for name, key in (("account", "image"), ("chat", "resources")):
            with patch.dict(container(updated, "webui", name), {key: "drift"}), self.assertRaises(ValueError):
                refresh.preview(updated)
        new_pins = dict(compact_pins, chat="d3"*32)
        future = self.official_update("skill-sharing-rollback", OFFICIAL_RELEASE_BASE=json.dumps(new_pins))
        restored_sharing = future.preview(refreshed)[2]
        self.assertEqual(container(restored_sharing, "webui", "chat")["image"], n.ui.image("chat", "d3"*32))
        self.assertEqual(container(restored_sharing, "webui", "chat")["resources"], n.ACCOUNT_RESOURCES)

    def test_print_worker_staged(self):
        self.advance("inference")
        self.advance("webui")
        container(self.apps,"webui","account")["env"].append(deepcopy(n.PRINT_ENV))
        pins = {"inference":IMAGES["api"],"account":IMAGES["api"],"chat":IMAGES["webui"],
                "documents":n.ui.BASELINE["document-worker"]}
        env = dict(PINS=json.dumps(dict.fromkeys(n.b.PINS,prior.PIN)))
        def release(stage, **changes):
            return self.official_update("print-worker"+stage,
                OFFICIAL_RELEASE_BASE=json.dumps(pins), **dict(env,**changes))
        db = prior.Usage()
        db.setUp()
        self.addCleanup(db.doCleanups)
        migrate = release("-migrate")
        plan = migrate.preview(self.apps)
        _, template, unchanged = migrate.migration_plan(plan,db.job,db.runs)
        self.assertEqual(unchanged,self.apps)
        self.assertEqual(template["containers"][0]["image"],n.ui.image("inference","d2"*32))
        db.runs["value"].append(dict(name=prior.RUN,properties=dict(status="Succeeded",endTime="now",template=template)))
        with self.assertRaises(ValueError):
            migrate.migration_plan(plan,db.job,db.runs)
        with self.assertRaises(ValueError):
            release("-inference")
        update = release("-inference",MIGRATION_EXECUTION=prior.RUN)
        step = update.preview(self.apps)
        _,_,apps = update.migration_plan(step,db.job,db.runs)
        self.assertEqual(apps["webui"],self.apps["webui"])
        with self.assertRaises(ValueError):
            release("")
        pins["inference"]="d2"*32
        installed = release("").preview(apps)[2]
        self.assertEqual(release("-rollback").preview(installed)[2],apps)
        self.assertEqual(container(installed,"webui","account")["env"], container(apps,"webui","account")["env"])
        pins.update(account="d2"*32,documents="d4"*32)
        with self.assertRaises(ValueError):
            release("-enable")
        env["WORKER_PRINT_PROFILE"]="f1"*32
        active = release("-enable").preview(installed)[2]
        expected = deepcopy(installed)
        container(expected,"webui","account")["env"].append(dict(name=n.PRINT_PROFILE,value="f1"*32))
        self.assertEqual(active,expected)
        self.assertEqual(release("-enable-rollback").preview(active)[2],installed)
        with self.assertRaises(ValueError):
            release("-enable-rollback",WORKER_PRINT_PROFILE="c2"*32).preview(active)

    def check_print_pair(self, compact, compact_pins):
        # The integrated worker may toggle only its profile on the reviewed split pair.
        compact_pins["inference"], compact_pins["account"] = n.PRINT_INTEGRATED_PAIR
        for kind, name in (("inference", "inference"), ("webui", "account")):
            container(compact, kind, name)["image"] = n.ui.image(name, compact_pins[name])
        container(compact, "webui", "account")["env"].append(deepcopy(n.PRINT_ENV))
        def toggle(suffix="", **changes):
            return self.official_update("print-worker-enable"+suffix, WORKER_PRINT_PROFILE="f1"*32,
                                        OFFICIAL_RELEASE_BASE=json.dumps(dict(compact_pins, **changes)))
        enabled = toggle().preview(compact)[2]
        expected = deepcopy(compact)
        container(expected, "webui", "account")["env"].append(dict(name=n.PRINT_PROFILE, value="f1"*32))
        self.assertEqual(enabled, expected)
        self.assertEqual(toggle("-rollback").preview(enabled)[2], compact)
        for key in ("inference", "account"):
            with self.assertRaises(ValueError):
                toggle(**{key: "ef"*32})
            with patch.dict(container(compact, "webui" if key == "account" else key, key),
                            image=n.ui.image(key, "ef"*32)), self.assertRaises(ValueError):
                toggle().preview(compact)
        with self.assertRaises(ValueError):
            toggle(documents_integrated=False, compact_resources=False)

    def test_delivery_binding(self):
        self.advance("inference")
        self.advance("webui")
        proof = self.official_update("print-preview")
        installed = proof.preview(self.apps)[2]
        pins = dict(proof.base, account="d2"*32, documents="d4"*32)
        binding = dict(clientId="abcabcab-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
                       principalId="bcabcabc-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
                       versions={k:v*32 for k,v in zip(n.files.FILES,"abc")},
                       relay="10.9.9.9", profile="ac"*32)
        def release(stage, **updates):
            return self.official_update(stage, OFFICIAL_RELEASE_BASE=json.dumps(pins),
                                        PRINT_RELAY_BINDING=json.dumps(dict(binding, **updates)))
        deploy = release("print-delivery")
        with self.assertRaises(ValueError):
            deploy.preview(self.apps)
        digest, body, active = deploy.preview(installed)
        self.assertEqual(digest, deploy.preview(installed)[0])
        for key in n.mcp.IDS:
            changed = release("print-delivery", **{key: "deadbeef-aaaa-bbbb-cccc-dddddddddddd"})
            reviewed, same_body, _ = changed.preview(installed)
            self.assertEqual(same_body, body)
            self.assertNotEqual(reviewed, digest)
        self.assertEqual(active["inference"], installed["inference"])
        for name in ("chat", "document-worker"):
            self.assertEqual(container(active, "webui", name), container(installed, "webui", name))
        account = container(active, "webui", "account")
        self.assertEqual(account["image"], container(installed, "webui", "account")["image"])
        self.assertEqual(account["volumeMounts"][-1], n.printing.Binding.mount)
        cfg = body["properties"]["configuration"]
        self.assertEqual(cfg["identitySettings"][-1], dict(identity=n.files.identity(SUB,"webui-print"), lifecycle="None"))
        for ref in cfg["secrets"][-3:]:
            self.assertTrue(ref["keyVaultUrl"].startswith("https://hhc-ai-nas-kv.vault.azure.net/secrets/hhc-print-relay-"))
        sharing = release("skill-sharing").preview(active)[2]
        self.assertEqual(container(sharing,"webui","account"), account)
        for bad in (dict(relay="127.0.0.1"), dict(relay="10.9.9.8"), dict(profile="af"*32),
                    dict(versions={}), dict(override=True)):
            with self.assertRaises(ValueError):
                release("print-delivery-rollback", **bad).preview(active)
        with self.assertRaises(ValueError):
            self.official_update("print-preview-rollback").preview(active)
        with patch.dict(container(active, "webui", "chat"), volumeMounts=[n.printing.Binding.mount]), self.assertRaises(ValueError):
            release("print-delivery-rollback").preview(active)
        with self.assertRaises(ValueError):
            release("print-delivery-cleanup").preview(active)
        _, undo, detached = release("print-delivery-rollback").preview(active)
        self.assertEqual(set(undo["properties"]), {"template"})
        self.assertEqual(container(detached,"webui","account"),container(installed,"webui","account"))
        _, cleanup, restored = release("print-delivery-cleanup").preview(detached)
        self.assertNotIn("template", cleanup["properties"])
        self.assertIsNone(cleanup["identity"]["userAssignedIdentities"][deploy.print_binding.role])
        self.assertEqual(restored, installed)

    def test_independent_documents_pin(self):
        self.advance("inference")
        self.advance("webui")
        pins = dict(self.official_update("account").base, documents="ab"*32)
        params = dict(OFFICIAL_RELEASE_BASE=json.dumps(pins))
        container(self.apps,"webui","document-worker")["image"] = n.ui.image("document-worker", pins["documents"])
        updated = self.official_update("account", **params).preview(self.apps)[2]
        self.assertEqual(container(updated,"webui","document-worker"), container(self.apps,"webui","document-worker"))
        proof = self.official_update("print-preview", **params).preview(self.apps)[2]
        self.assertEqual(self.official_update("print-preview-rollback", **params).preview(proof)[2], self.apps)

    def test_official_account_only(self):
        self.advance("inference")
        self.advance("webui")
        original = deepcopy(self.apps)
        forward = self.official_update("account")
        digest, body, installed = forward.preview(self.apps)
        self.assertEqual(self.apps, original)
        self.assertEqual(digest, forward.preview(self.apps)[0])
        expected = deepcopy(original)
        container(expected, "webui", "account")["image"] = n.ui.image("account", "d2"*32)
        self.assertEqual(installed, expected)
        self.assertEqual(body, {"properties":{"template":expected["webui"]["properties"]["template"]}})
        with self.assertRaises(ValueError):
            forward.preview(installed)
        back = self.official_update("account-rollback")
        self.assertEqual(back.preview(installed)[2], original)
        # An immutable sidecar-only release does not accept model/runtime,
        # identity, secret-version or official auth-settings drift.
        for kind, name, key in [
            ("inference", "inference", "AI_AZURE_MONTHLY_MICROS"),
            ("webui", "chat", "TOOL_SERVER_CONNECTIONS"),
            ("webui", "account", "WEBUI_MCP_NATIVE_OIDC"),
        ]:
            item = n.files.index(container(self.apps, kind, name)["env"])[key]
            with patch.dict(item, value="unreviewed"), self.assertRaises(ValueError):
                forward.preview(self.apps)
        with patch.dict(container(self.apps,"webui","chat"),image=n.ui.image("chat","d3"*32)), self.assertRaises(ValueError):
            forward.preview(self.apps)

    def test_inference_image_refresh_preserves_live_features_and_other_workloads(self):
        self.advance("inference")
        self.advance("webui")
        original = deepcopy(self.apps)
        ready = self.official_update("image-inference").preview(original)[2]
        pins = json.dumps({"inference": "d2"*32, "account": IMAGES["api"], "chat": IMAGES["webui"]})
        enabled = self.official_update("image-webui", OFFICIAL_RELEASE_BASE=pins).preview(ready)[2]
        enabled = self.official_update("personal-productivity", OFFICIAL_RELEASE_BASE=pins).preview(enabled)[2]
        for current, base in ((original, IMAGES["api"]), (enabled, "d2"*32)):
            protected = {**self.protected, "STAGE": "native-official-inference-refresh",
                         "OFFICIAL_RELEASE_BASE": json.dumps({"inference": base,
                             "account": IMAGES["api"], "chat": IMAGES["webui"]})}
            publication = {"api": "e3"*32, "webui": "d3"*32, "documents": "d4"*32}
            forward = n.OfficialUpdate(protected, publication)
            digest, body, projected = forward.preview(current)
            expected = deepcopy(current)
            container(expected, "inference", "inference")["image"] = n.ui.image("inference", "e3"*32)
            self.assertEqual(projected, expected)
            self.assertEqual(body, {"properties": {"template": expected["inference"]["properties"]["template"]}})
            self.assertEqual(digest, forward.preview(current)[0])
            with self.assertRaises(ValueError):
                forward.preview(projected)
            rollback = n.OfficialUpdate(dict(protected, STAGE="native-official-inference-refresh-rollback"), publication)
            self.assertEqual(rollback.preview(projected)[2], current)
            drift = deepcopy(current)
            n.files.index(container(drift, "inference", "inference")["env"])["AI_AZURE_MONTHLY_MICROS"]["value"] = "unexpected"
            with self.assertRaises(ValueError):
                forward.preview(drift)

    def test_official_provider_config_and_cleanup(self):
        self.advance("inference")
        self.advance("webui")
        self.apps = self.official_update("account").preview(self.apps)[2]
        # The provider change can reuse the known-good publication even
        # when the inference and account sidecar now use different images.
        pins = {"inference": IMAGES["api"], "account": "d2"*32, "chat": IMAGES["webui"]}
        desired = {"catalog": "e1"*16, "canva-client-secret": "e2"*16}
        params = dict(OFFICIAL_RELEASE_BASE=json.dumps(pins), MCP_CONFIG_DESIRED=json.dumps(desired))
        original = deepcopy(self.apps)
        apply = self.official_update("mcp-config", **params)
        digest, body, installed = apply.preview(self.apps)
        self.assertEqual(digest, apply.preview(self.apps)[0])
        self.assertEqual(self.apps, original)
        self.assertEqual(installed["inference"], original["inference"])
        self.assertEqual(installed["webui"]["identity"], original["webui"]["identity"])
        for name in ("account", "chat", "document-worker"):
            self.assertEqual(container(installed, "webui", name), container(original, "webui", name))
        cfg = installed["webui"]["properties"]["configuration"]
        refs = n.files.index(cfg["secrets"])
        self.assertIn("mcp-catalog", refs)
        self.assertIn("mcp-cat-" + desired["catalog"][:12], refs)
        self.assertIn("mcp-cva-" + desired["canva-client-secret"][:12], refs)
        mounts = n.files.index(installed["webui"]["properties"]["template"]["volumes"])["hhc-mcp"]["secrets"]
        self.assertIn(dict(secretRef="mcp-cva-"+desired["canva-client-secret"][:12],path="canva-client-secret"),mounts)
        self.assertNotIn(dict(secretRef="mcp-catalog",path="catalog.json"),mounts)
        cleanup = self.official_update("mcp-config-cleanup", **params)
        _, clean_body, clean = cleanup.preview(installed)
        self.assertEqual(set(clean_body["properties"]), {"configuration"})
        self.assertEqual(installed["webui"]["properties"]["template"], clean["webui"]["properties"]["template"])
        self.assertNotIn("mcp-catalog",n.files.index(clean["webui"]["properties"]["configuration"]["secrets"]))
        rollback = self.official_update("mcp-config-rollback", **params)
        rollback_cleanup = self.official_update("mcp-config-rollback-cleanup", **params)
        for current in (installed,clean):
            reverted=rollback.preview(current)[2]
            final=rollback_cleanup.preview(reverted)[2]
            self.assertEqual(n.snapshot(final["webui"]),n.snapshot(original["webui"]))
            self.assertEqual(final["inference"],original["inference"])
        with patch.dict(n.files.index(cfg["secrets"])["mcp-cat-"+desired["catalog"][:12]],identity="unexpected"), self.assertRaises(ValueError):
            cleanup.preview(installed)
        with self.assertRaises(ValueError):
            apply.preview(installed)

    def test_official_skill_sharing_is_independent(self):
        self.advance("inference")
        self.advance("webui")
        original=deepcopy(self.apps)
        sharing=self.official_update("skill-sharing")
        digest,body,enabled=sharing.preview(self.apps)
        expected=deepcopy(original)
        container(expected,"webui","chat")["env"].extend(deepcopy(list(n.SKILL_SHARING_ENV.values())))
        self.assertEqual(enabled,expected)
        self.assertEqual(self.apps,original)
        self.assertEqual(body,{"properties":{"template":expected["webui"]["properties"]["template"]}})
        self.assertEqual(digest,sharing.preview(original)[0])
        with self.assertRaises(ValueError):
            sharing.preview(enabled)
        rollback=self.official_update("skill-sharing-rollback")
        self.assertEqual(rollback.preview(enabled)[2],original)
        # New image and MCP config releases preserve the independently enabled settings.
        account=self.official_update("account")
        upgraded=account.preview(enabled)[2]
        self.assertEqual(container(upgraded,"webui","chat"),container(enabled,"webui","chat"))
        config=self.official_update("mcp-config",
            MCP_CONFIG_DESIRED=json.dumps({"catalog":"e1"*16,"canva-client-secret":"e2"*16}))
        configured=config.preview(enabled)[2]
        self.assertEqual(container(configured,"webui","chat"),container(enabled,"webui","chat"))
        # Partial changes, wrong values, secret refs and duplicate flags fail closed.
        for entries in ([dict(next(iter(n.SKILL_SHARING_ENV.values())))],
                        [dict(v,value="false") for v in n.SKILL_SHARING_ENV.values()],
                        [*n.SKILL_SHARING_ENV.values(),next(iter(n.SKILL_SHARING_ENV.values()))],
                        [dict(v,secretRef="unexpected") for v in n.SKILL_SHARING_ENV.values()]):
            drift=deepcopy(original)
            container(drift,"webui","chat")["env"].extend(entries)
            with self.assertRaises(ValueError):
                sharing.preview(drift)
            with self.assertRaises(ValueError):
                account.preview(drift)

    def test_official_background_tasks_are_independent(self):
        self.advance("inference")
        self.advance("webui")
        original=deepcopy(self.official_update("skill-sharing").preview(self.apps)[2])
        tasks=self.official_update("background-tasks")
        digest,body,enabled=tasks.preview(original)
        expected=deepcopy(original)
        env=n.files.index(container(expected,"webui","chat")["env"])
        for name in n.BACKGROUND_TASK_NAMES:
            env[name]["value"]="true"
        self.assertEqual(enabled,expected)
        self.assertEqual(body,{"properties":{"template":expected["webui"]["properties"]["template"]}})
        self.assertEqual(digest,tasks.preview(original)[0])
        with self.assertRaises(ValueError):
            tasks.preview(enabled)
        rollback=self.official_update("background-tasks-rollback")
        self.assertEqual(rollback.preview(enabled)[2],original)
        account=self.official_update("account")
        upgraded=account.preview(enabled)[2]
        self.assertEqual(container(upgraded,"webui","chat"),container(enabled,"webui","chat"))
        config=self.official_update("mcp-config",
            MCP_CONFIG_DESIRED=json.dumps({"catalog":"e1"*16,"canva-client-secret":"e2"*16}))
        configured=config.preview(enabled)[2]
        self.assertEqual(container(configured,"webui","chat"),container(enabled,"webui","chat"))
        sharing_rollback=self.official_update("skill-sharing-rollback")
        unshared=sharing_rollback.preview(enabled)[2]
        self.assertTrue(all(n.files.index(container(unshared,"webui","chat")["env"])[k]["value"]=="true"
                            for k in n.BACKGROUND_TASK_NAMES))
        drift=deepcopy(original)
        n.files.index(container(drift,"webui","chat")["env"])[n.BACKGROUND_TASK_NAMES[0]]["value"]="true"
        with self.assertRaises(ValueError):
            tasks.preview(drift)
        with self.assertRaises(ValueError):
            account.preview(drift)

    def test_official_attachment_capacity_independent(self):
        self.advance("inference")
        self.advance("webui")
        self.apps=self.official_update("skill-sharing").preview(self.apps)[2]
        self.apps=self.official_update("background-tasks").preview(self.apps)[2]
        before=deepcopy(self.apps)
        capacity=self.official_update("attachment-capacity")
        digest,body,raised=capacity.preview(before)
        expected=deepcopy(before)
        entries=n.files.index(container(expected,"webui","chat")["env"])
        for key,value in n.ATTACHMENT_CAPACITY_RAISED.items():
            entries[key]["value"]=value
        self.assertEqual(raised,expected)
        self.assertEqual(body,{"properties":{"template":expected["webui"]["properties"]["template"]}})
        self.assertEqual(digest,capacity.preview(before)[0])
        rollback=self.official_update("attachment-capacity-rollback")
        self.assertEqual(rollback.preview(raised)[2],before)
        account=self.official_update("account")
        self.assertEqual(container(account.preview(raised)[2],"webui","chat"),container(raised,"webui","chat"))
        config=self.official_update("mcp-config",
            MCP_CONFIG_DESIRED=json.dumps({"catalog":"e1"*16,"canva-client-secret":"e2"*16}))
        self.assertEqual(container(config.preview(raised)[2],"webui","chat"),container(raised,"webui","chat"))
        for stage in ("background-tasks-rollback","skill-sharing-rollback"):
            updated=self.official_update(stage).preview(raised)[2]
            updated_env=n.files.index(container(updated,"webui","chat")["env"])
            self.assertTrue(all(updated_env[key]["value"]==value for key,value in n.ATTACHMENT_CAPACITY_RAISED.items()))
        drift=deepcopy(before)
        n.files.index(container(drift,"webui","chat")["env"])["FILE_MAX_SIZE"]["value"]="25"
        with self.assertRaises(ValueError):
            capacity.preview(drift)
        with self.assertRaises(ValueError):
            account.preview(drift)

    def test_official_native_image_generation_order_and_rollback(self):
        self.advance("inference")
        self.advance("webui")
        self.apps=self.official_update("skill-sharing").preview(self.apps)[2]
        self.apps=self.official_update("background-tasks").preview(self.apps)[2]
        self.apps=self.official_update("attachment-capacity").preview(self.apps)[2]
        original=deepcopy(self.apps)
        with self.assertRaises(ValueError):
            self.official_update("image-webui").preview(original)
        inference=self.official_update("image-inference")
        digest,body,inference_ready=inference.preview(original)
        expected=deepcopy(original)
        c=container(expected,"inference","inference")
        c["image"]=n.ui.image("inference","d2"*32)
        c["env"].append(deepcopy(n.IMAGE_INFERENCE_ENV))
        self.assertEqual(inference_ready,expected)
        self.assertEqual(inference_ready["webui"],original["webui"])
        self.assertEqual(body,{"properties":{"template":expected["inference"]["properties"]["template"]}})
        self.assertEqual(digest,inference.preview(original)[0])
        with self.assertRaises(ValueError):
            inference.preview(inference_ready)
        # The provider leg must be pinned to its newly approved digest before
        # the WebUI can expose the capability.
        updated_pins=json.dumps({"inference":"d2"*32,"account":IMAGES["api"],"chat":IMAGES["webui"]})
        with self.assertRaises(ValueError):
            self.official_update("image-webui").preview(inference_ready)
        webui=self.official_update("image-webui",OFFICIAL_RELEASE_BASE=updated_pins)
        ui_digest,ui_body,enabled=webui.preview(inference_ready)
        self.assertEqual(ui_digest,webui.preview(inference_ready)[0])
        self.assertEqual(enabled["inference"],inference_ready["inference"])
        expected=deepcopy(inference_ready)
        chat=container(expected,"webui","chat")
        entries=n.files.index(chat["env"])
        entries["ENABLE_IMAGE_GENERATION"]["value"]="true"
        entries["DEFAULT_MODEL_METADATA"]["value"]=n.image_model_metadata(True)
        chat["env"].extend(deepcopy([entry for key,entry in n.IMAGE_WEBUI_PROFILE.items() if key not in n.IMAGE_WEBUI_BASE]))
        self.assertEqual(enabled,expected)
        self.assertEqual(ui_body,{"properties":{"template":expected["webui"]["properties"]["template"]}})
        meta=json.loads(entries["DEFAULT_MODEL_METADATA"]["value"])
        self.assertTrue(meta["capabilities"]["image_generation"])
        self.assertTrue(meta["builtinTools"]["image_generation"])
        self.assertEqual(meta["defaultFeatureIds"],["web_search"])
        self.assertIn(dict(name="IMAGES_OPENAI_API_KEY",secretRef="native-embedding"),chat["env"])
        rollback_inference=self.official_update("image-inference-rollback")
        with self.assertRaises(ValueError):
            rollback_inference.preview(enabled)
        rollback_webui=self.official_update("image-webui-rollback",OFFICIAL_RELEASE_BASE=updated_pins)
        self.assertEqual(rollback_webui.preview(enabled)[2],inference_ready)
        self.assertEqual(rollback_inference.preview(inference_ready)[2],original)
        # Other config and account releases keep the image settings intact.
        for stage in ("attachment-capacity-rollback","skill-sharing-rollback","background-tasks-rollback","account"):
            next_apps=self.official_update(stage,OFFICIAL_RELEASE_BASE=updated_pins).preview(enabled)[2]
            next_env=n.files.index(container(next_apps,"webui","chat")["env"])
            self.assertTrue(all(next_env[k]==v for k,v in n.IMAGE_WEBUI_PROFILE.items()))
            self.assertEqual(next_apps["inference"],enabled["inference"])
        config=self.official_update("mcp-config",OFFICIAL_RELEASE_BASE=updated_pins,
            MCP_CONFIG_DESIRED=json.dumps({"catalog":"e1"*16,"canva-client-secret":"e2"*16}))
        next_apps=config.preview(enabled)[2]
        self.assertEqual(container(next_apps,"webui","chat"),container(enabled,"webui","chat"))
        # Drift to a broader capability, invalid key ref, wrong base URL or
        # false server gate is rejected even by unrelated official stages.
        account=self.official_update("account",OFFICIAL_RELEASE_BASE=updated_pins)
        for key in ("IMAGE_GENERATION_MODEL","IMAGES_OPENAI_API_BASE_URL","IMAGES_OPENAI_API_KEY","DEFAULT_MODEL_METADATA"):
            drift=deepcopy(enabled)
            n.files.index(container(drift,"webui","chat")["env"])[key]["value"]="unexpected"
            with self.assertRaises(ValueError):
                account.preview(drift)
        drift=deepcopy(enabled)
        n.files.index(container(drift,"inference","inference")["env"])["AI_WEBUI_NATIVE_IMAGES"]["value"]="false"
        with self.assertRaises(ValueError):
            account.preview(drift)
        drift=deepcopy(enabled)
        container(drift,"webui","chat")["env"].append(dict(name="IMAGES_OPENAI_API_VERSION",value="unreviewed"))
        with self.assertRaises(ValueError):
            account.preview(drift)

    def test_official_native_personal_productivity_independent_profiles(self):
        self.advance("inference")
        self.advance("webui")
        self.apps=self.official_update("skill-sharing").preview(self.apps)[2]
        self.apps=self.official_update("background-tasks").preview(self.apps)[2]
        self.apps=self.official_update("attachment-capacity").preview(self.apps)[2]
        original=deepcopy(self.apps)
        productivity=self.official_update("personal-productivity")
        digest,body,enabled=productivity.preview(original)
        self.assertEqual(digest,productivity.preview(original)[0])
        expected=deepcopy(original)
        chat=container(expected,"webui","chat")
        entries=n.files.index(chat["env"])
        base=json.loads(entries["DEFAULT_MODEL_METADATA"]["value"])
        new=deepcopy(base)
        new["builtinTools"].update(dict.fromkeys(n.PERSONAL_PRODUCTIVITY_TOOLS, True))
        entries["DEFAULT_MODEL_METADATA"]["value"]=n.COMPACT(new)
        chat["env"].append(deepcopy(n.PERSONAL_PRODUCTIVITY_ENV))
        self.assertEqual(enabled,expected)
        self.assertEqual(body,{"properties":{"template":expected["webui"]["properties"]["template"]}})
        rollback=self.official_update("personal-productivity-rollback")
        self.assertEqual(rollback.preview(enabled)[2],original)
        with self.assertRaises(ValueError):
            productivity.preview(enabled)
        with self.assertRaises(ValueError):
            rollback.preview(original)
        pin=json.dumps({"inference":"d2"*32,"account":IMAGES["api"],"chat":IMAGES["webui"]})
        image_inference=self.official_update("image-inference")
        image_webui=self.official_update("image-webui",OFFICIAL_RELEASE_BASE=pin)
        image_only=image_webui.preview(image_inference.preview(original)[2])[2]
        both=image_webui.preview(image_inference.preview(enabled)[2])[2]
        both_reverse=self.official_update("personal-productivity",OFFICIAL_RELEASE_BASE=pin).preview(image_only)[2]
        # The two enablement orders preserve the same entries; additions stay
        # in original positions for exact independent rollback.
        canonical=lambda apps:n.files.index(container(apps,"webui","chat")["env"])
        self.assertEqual(canonical(both_reverse),canonical(both))
        self.assertEqual(self.official_update("personal-productivity-rollback",OFFICIAL_RELEASE_BASE=pin).preview(both)[2],image_only)
        image_rollback=self.official_update("image-webui-rollback",OFFICIAL_RELEASE_BASE=pin)
        self.assertEqual(image_rollback.preview(both)[2],image_inference.preview(enabled)[2])
        for stage in ("account","skill-sharing-rollback","background-tasks-rollback","attachment-capacity-rollback"):
            next_apps=self.official_update(stage,OFFICIAL_RELEASE_BASE=pin).preview(both)[2]
            next_env=n.files.index(container(next_apps,"webui","chat")["env"])
            self.assertEqual(next_env["DEFAULT_MODEL_METADATA"]["value"],n.image_model_metadata(True,True))
            self.assertEqual(next_env["ENABLE_TASKS"],n.PERSONAL_PRODUCTIVITY_ENV)
        config=self.official_update("mcp-config",OFFICIAL_RELEASE_BASE=pin,
            MCP_CONFIG_DESIRED=json.dumps({"catalog":"e1"*16,"canva-client-secret":"e2"*16}))
        self.assertEqual(container(config.preview(both)[2],"webui","chat"),container(both,"webui","chat"))
        # An incomplete or broadened category profile must not be normalized.
        account=self.official_update("account",OFFICIAL_RELEASE_BASE=pin)
        for flag in ("notes","channels","tasks"):
            drift=deepcopy(both)
            metadata=n.files.index(container(drift,"webui","chat")["env"])["DEFAULT_MODEL_METADATA"]
            wrong=json.loads(metadata["value"])
            wrong["builtinTools"][flag]=not wrong["builtinTools"][flag]
            metadata["value"]=n.COMPACT(wrong)
            with self.assertRaises(ValueError):
                account.preview(drift)
        drift=deepcopy(both)
        n.files.index(container(drift,"webui","chat")["env"])["ENABLE_TASKS"]["value"]="false"
        with self.assertRaises(ValueError):
            account.preview(drift)
        drift=deepcopy(both)
        container(drift,"webui","chat")["env"].remove(n.PERSONAL_PRODUCTIVITY_ENV)
        with self.assertRaises(ValueError):
            account.preview(drift)

    def test_official_weekly_independent_document_pin_and_flags(self):
        self.advance("inference")
        self.advance("webui")
        for stage in ("skill-sharing", "background-tasks", "attachment-capacity", "personal-productivity"):
            self.apps=self.official_update(stage).preview(self.apps)[2]
        path="/文字事工/fixture-weekly/published.json"
        profile=n.weekly_settings(path)
        old_pins={"inference":IMAGES["api"],"account":IMAGES["api"],"chat":IMAGES["webui"]}
        new_pins={**old_pins,"account":"d2"*32,"documents":"d4"*32}
        with self.assertRaises(ValueError):
            self.official_update("weekly")
        for invalid in ("/文字事工/published.json","/elsewhere/fixture/published.json","/文字事工/backup/published.json",
                        "/文字事工/fixture/../published.json","/文字事工/fixture/other.json"):
            with self.subTest(invalid=invalid),self.assertRaises(ValueError):
                self.official_update("weekly",WEEKLY_NAS_PATH=invalid)
        # Existing document digest and print enablement are independent, and
        # the legacy three-key base still means the original document digest.
        for documents_pin in (None,"d8"*32):
            for print_enabled in (False,True):
                with self.subTest(documents_pin=documents_pin,print_enabled=print_enabled):
                    original=deepcopy(self.apps)
                    pins=old_pins.copy()
                    if documents_pin is not None:
                        pins["documents"]=documents_pin
                        container(original,"webui","document-worker")["image"]=n.ui.image("document-worker",documents_pin)
                    if print_enabled:
                        container(original,"webui","account")["env"].append(deepcopy(n.PRINT_ENV))
                    enable=self.official_update("weekly",OFFICIAL_RELEASE_BASE=json.dumps(pins),WEEKLY_NAS_PATH=path)
                    digest,body,enabled=enable.preview(original)
                    expected=deepcopy(original)
                    account=container(expected,"webui","account")
                    account["image"]=n.ui.image("account","d2"*32)
                    account["env"].extend(deepcopy(list(profile.values())))
                    container(expected,"webui","document-worker")["image"]=n.ui.image("document-worker","d4"*32)
                    self.assertEqual(enabled,expected)
                    self.assertEqual(body,{"properties":{"template":expected["webui"]["properties"]["template"]}})
                    self.assertEqual(digest,enable.preview(original)[0])
                    other=self.official_update("weekly",OFFICIAL_RELEASE_BASE=json.dumps(pins),WEEKLY_NAS_PATH=path.replace("fixture-weekly","revised"))
                    self.assertNotEqual(digest,other.preview(original)[0])
                    with self.assertRaises(ValueError):
                        enable.preview(enabled)
                    options=dict(OFFICIAL_RELEASE_BASE=json.dumps(new_pins),WEEKLY_NAS_PATH=path)
                    disable=self.official_update("weekly-rollback",**options)
                    rolled=disable.preview(enabled)[2]
                    expected_rollback=deepcopy(expected)
                    container(expected_rollback,"webui","account")["env"]=[entry for entry in account["env"] if entry["name"] not in profile]
                    self.assertEqual(rolled,expected_rollback)
                    # The same published images can re-enable the exact two
                    # flags without churning any container digest.
                    self.assertEqual(self.official_update("weekly",**options).preview(rolled)[2],enabled)
                    for stage in ("skill-sharing-rollback","background-tasks-rollback","attachment-capacity-rollback","personal-productivity-rollback","image-inference"):
                        next_apps=self.official_update(stage,**options).preview(enabled)[2]
                        self.assertEqual(container(next_apps,"webui","account"),container(enabled,"webui","account"))
                        self.assertEqual(container(next_apps,"webui","document-worker"),container(enabled,"webui","document-worker"))
                    config=self.official_update("mcp-config",MCP_CONFIG_DESIRED=json.dumps({"catalog":"e1"*16,"canva-client-secret":"e2"*16}),**options)
                    self.assertEqual(container(config.preview(enabled)[2],"webui","account"),container(enabled,"webui","account"))
                    # Any incomplete, broadened or changed path profile and
                    # any document pin drift must fail on an unrelated stage.
                    sharing=self.official_update("skill-sharing-rollback",**options)
                    for flag,value in (("HHC_WEEKLY_READ_ENABLED","false"),("HHC_WEEKLY_NAS_PATH",path.replace("fixture-weekly","other"))):
                        drift=deepcopy(enabled)
                        n.files.index(container(drift,"webui","account")["env"])[flag]["value"]=value
                        with self.assertRaises(ValueError):
                            sharing.preview(drift)
                    drift=deepcopy(enabled)
                    container(drift,"webui","account")["env"].append(dict(name="HHC_WEEKLY_OTHER",value="unexpected"))
                    with self.assertRaises(ValueError):
                        sharing.preview(drift)
                    drift=deepcopy(enabled)
                    container(drift,"webui","document-worker")["image"]=n.ui.image("document-worker","d8"*32)
                    with self.assertRaises(ValueError):
                        sharing.preview(drift)
                    with self.assertRaises(ValueError):
                        self.official_update("skill-sharing-rollback",OFFICIAL_RELEASE_BASE=json.dumps(new_pins)).preview(enabled)

    def test_official_weekly_readiness_document_worker_revision(self):
        self.advance("inference")
        self.advance("webui")
        release=self.official_update("weekly",WEEKLY_NAS_PATH="/文字事工/fixture-weekly/published.json")
        projected=release.preview(self.apps)[2]
        observed=deepcopy(projected)
        observed["webui"]["properties"].update(latestReadyRevisionName="hhc-webui--weekly",latestRevisionName="hhc-webui--weekly")
        revision_drift=False

        def read(sub, kind, path=""):
            app=observed[kind]
            if path:
                template=deepcopy(app["properties"]["template"])
                if revision_drift and kind=="webui":
                    n.files.index(template["containers"])["document-worker"]["image"]=n.ui.image("document-worker","f0"*32)
                return {"properties":{"active":True,"trafficWeight":100,"healthState":"Healthy","template":template}}
            return deepcopy(app)

        with patch.object(n,"read",read):
            self.assertTrue(release.ready(projected))
            revision_drift=True
            with self.assertRaises(ValueError):
                release.ready(projected)

    def test_official_weekly_reviewed_digest_and_private_path(self):
        self.advance("inference")
        self.advance("webui")
        publication={"api":"d2"*32,"webui":"d3"*32,"documents":"d4"*32}
        pins=json.dumps({"inference":IMAGES["api"],"account":IMAGES["api"],"chat":IMAGES["webui"]})
        path="/文字事工/fixture-weekly/published.json"
        receipt="\n".join(n.ui.image(k,publication[n.ui.KINDS[k]]) for k in ("account","document-worker","chat"))
        original=deepcopy(self.apps)

        def read(sub,kind,route=""):
            app=self.apps[kind]
            if route:
                return {"properties":{"active":True,"trafficWeight":100,"healthState":"Healthy",
                                      "template":deepcopy(app["properties"]["template"])}}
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
            self.assertEqual(url,n.url(SUB,"webui"))
            self.assertEqual(set(body["properties"]),{"template"})
            p=self.apps["webui"]["properties"]
            p["template"]=deepcopy(body["properties"]["template"])
            p["latestReadyRevisionName"]=p["latestRevisionName"]="hhc-webui--weekly"
            self.assertEqual(self.apps["inference"],original["inference"])
            self.assertEqual(container(self.apps,"webui","chat"),container(original,"webui","chat"))

        env=dict(self.protected,STAGE="native-official-weekly",REVIEWED="",OFFICIAL_RELEASE_BASE=pins,WEEKLY_NAS_PATH=path)
        with patch.dict(os.environ,env),patch.object(n,"read",read),patch.object(n.b,"az",az), \
             patch.object(n.files,"patch",side_effect=apply) as write, \
             patch.object(n.Path,"read_text",lambda p:prior.SHA if p.name=="revision" else receipt), \
             redirect_stdout(io.StringIO()) as out:
            n.main()
            digest=out.getvalue().strip().split()[-1]
            self.assertRegex(digest,"^[0-9a-f]{64}$")
            self.assertNotIn(path,out.getvalue())
            os.environ["REVIEWED"]="0"*64
            with self.assertRaises(ValueError):
                n.main()
            write.assert_not_called()
            os.environ["REVIEWED"]=digest
            n.main()
            write.assert_called_once()
            self.assertNotIn(path,out.getvalue())
        self.assertEqual(n.files.index(container(self.apps,"webui","account")["env"])["HHC_WEEKLY_NAS_PATH"]["value"],path)

    def test_official_image_inference_readiness(self):
        self.advance("inference")
        self.advance("webui")
        release=self.official_update("image-inference")
        projected=release.preview(self.apps)[2]
        observed=deepcopy(projected)
        observed["inference"]["properties"]["latestReadyRevisionName"]="hhc-ai-api--image"
        observed["inference"]["properties"]["latestRevisionName"]="hhc-ai-api--image"

        def read(sub,kind,path=""):
            app=observed[kind]
            if path:
                return {"properties":{"active":True,"trafficWeight":100,"healthState":"Healthy",
                    "template":deepcopy(app["properties"]["template"])}}
            return deepcopy(app)

        with patch.object(n,"read",read):
            self.assertTrue(release.ready(projected))
            with patch.dict(observed["webui"]["properties"],latestReadyRevisionName="hhc-webui--unreviewed"),self.assertRaises(ValueError):
                release.ready(projected)

    def test_official_cleanup_waits_for_exact_config(self):
        self.advance("inference")
        self.advance("webui")
        params = dict(MCP_CONFIG_DESIRED=json.dumps({"catalog":"e1"*16,"canva-client-secret":"e2"*16}))
        installed = self.official_update("mcp-config", **params).preview(self.apps)[2]
        cleanup = self.official_update("mcp-config-cleanup", **params)
        projected = cleanup.preview(installed)[2]
        cleanup.previous = {k:n.snapshot(installed[k]) for k in n.ROLES}
        observed = deepcopy(installed)

        def read(sub, kind, path=""):
            app = observed[kind]
            if path == "/revisions":
                return {"value":[{"name":app["properties"]["latestReadyRevisionName"],"properties":{"active":True}}]}
            if path:
                return {"properties":{"active":True,"trafficWeight":100,"healthState":"Healthy",
                    "template":deepcopy(app["properties"]["template"])}}
            return deepcopy(app)

        with patch.object(n,"read",read):
            self.assertFalse(cleanup.ready(projected))
            observed=deepcopy(projected)
            self.assertTrue(cleanup.ready(projected))
            with patch.dict(observed["inference"]["properties"]["configuration"],activeRevisionsMode="Multiple"), self.assertRaises(ValueError):
                cleanup.ready(projected)

    def test_official_nas_rw_config_only(self):
        self.advance("inference")
        self.advance("webui")
        # Preserve all independently reviewed #58 profiles, including the
        # active image inference revision, through the NAS config-only step.
        apps = self.apps
        for stage in ("skill-sharing", "background-tasks", "attachment-capacity", "personal-productivity", "image-inference"):
            apps = self.official_update(stage).preview(apps)[2]
        pin = json.dumps({"inference":"d2"*32,"account":IMAGES["api"],"chat":IMAGES["webui"]})
        apps = self.official_update("image-webui", OFFICIAL_RELEASE_BASE=pin).preview(apps)[2]
        original = deepcopy(apps)
        raw = json.dumps({"clientId":"c1"*4+"-aaaa-4aaa-8aaa-"+"a"*12,
                          "principalId":"c2"*4+"-bbbb-4bbb-8bbb-"+"b"*12,
                          "scope":"/fixture/pilot", "relay":"10.0.0.9",
                          "versions":{slot: str(i+1)*32 for i,slot in enumerate(n.nas_rw.SLOTS)}})
        with patch.object(n.nas_rw,"PILOT_SCOPE_HASH",prior.service.sha("/fixture/pilot")):
            bindings = dict(OFFICIAL_RELEASE_BASE=pin, NAS_RW_BINDING=raw)
            release = self.official_update("nas-rw", **bindings)
            digest, body, enabled = release.preview(apps)
            self.assertEqual(apps, original)
            self.assertEqual(digest, release.preview(original)[0])
            self.assertEqual(enabled["inference"], original["inference"])
            self.assertEqual(container(enabled,"webui","chat"),container(original,"webui","chat"))
            self.assertEqual(container(enabled,"webui","document-worker"),container(original,"webui","document-worker"))
            account = container(enabled,"webui","account")
            self.assertEqual(account["image"],container(original,"webui","account")["image"])
            self.assertEqual(account["env"],container(original,"webui","account")["env"]+release.nas_rw.env)
            self.assertEqual(account["volumeMounts"],container(original,"webui","account")["volumeMounts"]+[n.nas_rw.MOUNT])
            p = enabled["webui"]["properties"]
            self.assertEqual(p["template"]["volumes"],original["webui"]["properties"]["template"]["volumes"]+[n.nas_rw.VOLUME])
            role = release.nas_rw.role
            self.assertEqual(body["identity"]["userAssignedIdentities"][role], {})
            self.assertEqual(p["configuration"]["secrets"][-6:],release.nas_rw.refs)
            self.assertEqual(p["configuration"]["identitySettings"][-1],release.nas_rw.setting)
            self.assertEqual(set(body["properties"]),{"template","configuration"})
            # Future account-image and other native profile releases must
            # preserve the active RW projection exactly, without regranting.
            image = self.official_update("account",**bindings).preview(enabled)[2]
            self.assertEqual(release.nas_rw.state(image["webui"]),"active")
            self.assertEqual(image["webui"]["properties"]["configuration"],p["configuration"])
            self.assertEqual(self.official_update("skill-sharing-rollback",**bindings).preview(enabled)[2]["webui"]["identity"],enabled["webui"]["identity"])
            config = self.official_update("mcp-config",**bindings,
                MCP_CONFIG_DESIRED=json.dumps({"catalog":"e1"*16,"canva-client-secret":"e2"*16})).preview(enabled)[2]
            self.assertEqual(release.nas_rw.state(config["webui"]),"active")
            # Print rollout and its receipt-bound rollback keep the NAS grant.
            proof = self.official_update("print-preview", **bindings).preview(enabled)[2]
            self.assertEqual(self.official_update("print-preview-rollback", **bindings).preview(proof)[2], enabled)
            # A newer weekly release moves both sidecar and document images.
            # Undoing either reader setting or the writer mount cannot put an
            # older image back, remove proofing or expose a physical printer.
            pins = dict(json.loads(pin), account="d2"*32, documents="d4"*32)
            options = dict(bindings, OFFICIAL_RELEASE_BASE=json.dumps(pins),
                           WEEKLY_NAS_PATH="/文字事工/fixture-weekly/published.json")
            weekly = n.OfficialUpdate(dict(self.protected, **options, STAGE="native-official-weekly"),
                                      {"api":"f2"*32, "webui":"f3"*32, "documents":"f4"*32})
            combined = weekly.preview(proof)[2]
            self.assertEqual(release.nas_rw.state(combined["webui"]), "active")
            options["OFFICIAL_RELEASE_BASE"] = json.dumps(dict(pins, account="f2"*32, documents="f4"*32))
            def project(stage, current):
                return self.official_update(stage, **options).preview(current)[2]
            # Synthetic projection only. A binding in protected settings must
            # leave proof-only paths unchanged until a separate delivery stage.
            options["PRINT_RELAY_BINDING"] = json.dumps(dict(
                clientId="abcabcab-aaaa-aaaa-aaaa-aaaaaaaaaaaa", principalId="bcabcabc-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
                versions={k:v*32 for k,v in zip(n.files.FILES,"abc")}, relay="10.9.9.9", profile="ac"*32))
            delivery = project("print-delivery", combined)
            # #63 inference refresh is image-only even with every independently
            # enabled reader, writer, proof, delivery mount and model profile.
            refresh_env = dict(self.protected, **options, STAGE="native-official-inference-refresh")
            publication = {"api":"e3"*32, "webui":"e4"*32, "documents":"e5"*32}
            refresh = n.OfficialUpdate(refresh_env, publication)
            digest, body, refreshed = refresh.preview(delivery)
            expected_refresh = deepcopy(delivery)
            container(expected_refresh,"inference","inference")["image"] = n.ui.image("inference",publication["api"])
            self.assertEqual(refreshed,expected_refresh)
            self.assertEqual(body,{"properties":{"template":expected_refresh["inference"]["properties"]["template"]}})
            self.assertEqual(digest,refresh.preview(delivery)[0])
            refresh_rollback = n.OfficialUpdate(dict(refresh_env,STAGE="native-official-inference-refresh-rollback"), publication)
            self.assertEqual(refresh_rollback.preview(refreshed)[2],delivery)
            def undo_print(current):
                return project("print-delivery-cleanup", project("print-delivery-rollback", current))
            self.assertEqual(undo_print(delivery), combined)
            self.assertEqual(undo_print(project("weekly-rollback", delivery)), project("weekly-rollback", combined))
            self.assertEqual(undo_print(project("nas-rw-cleanup", project("nas-rw-rollback", delivery))),
                             project("nas-rw-cleanup", project("nas-rw-rollback", combined)))
            restored = project("nas-rw-cleanup", project("nas-rw-rollback", project("weekly-rollback", combined)))
            self.assertEqual(project("weekly-rollback", project("nas-rw-cleanup", project("nas-rw-rollback", combined))), restored)
            expected = deepcopy(original)
            container(expected,"webui","account")["env"].append(n.PRINT_ENV)
            container(expected,"webui","account")["image"] = n.ui.image("account", "f2"*32)
            container(expected,"webui","document-worker")["image"] = n.ui.image("document-worker", "f4"*32)
            self.assertEqual(restored, expected)
            with self.assertRaises(ValueError):
                self.official_update("print-preview-rollback", **bindings).preview(combined)
            rollback = self.official_update("nas-rw-rollback",**bindings)
            _, undo, detached = rollback.preview(enabled)
            self.assertEqual(set(undo["properties"]),{"template"})
            self.assertEqual(detached["webui"]["properties"]["template"],original["webui"]["properties"]["template"])
            self.assertEqual(detached["webui"]["properties"]["configuration"],p["configuration"])
            cleanup = self.official_update("nas-rw-cleanup",**bindings)
            _, remove, final = cleanup.preview(detached)
            self.assertEqual(final,original)
            current = detached["webui"]["properties"]["latestReadyRevisionName"]
            live = dict(name=current, properties=dict(active=True))
            old = dict(name="older", properties=dict(active=True))
            revisions = dict(value=[live, old])
            def read_fixture(sub, kind, path=""):
                return deepcopy(revisions if path == "/revisions" else detached[kind])
            pins = json.loads(raw)
            def identity_fixture(*args):
                require_name = args[args.index("--name")+1]
                self.assertEqual(require_name,"hhc-ai-api-nas-rw")
                return dict(id=role, **{k:pins[k] for k in n.mcp.IDS})
            with patch.object(n,"read",read_fixture), patch.object(cleanup,"verify_roles"), patch.object(cleanup,"active"), patch.object(n.b,"az",identity_fixture):
                with self.assertRaises(ValueError):
                    cleanup.prepare()
                old["properties"]["active"] = False
                self.assertEqual(cleanup.prepare()[2],final)
            self.assertEqual(remove["identity"]["userAssignedIdentities"][role],None)
            self.assertEqual(set(remove["properties"]),{"configuration"})
            for stage,state in (("nas-rw",enabled),("nas-rw-rollback",original),("nas-rw-cleanup",enabled),("nas-rw-cleanup",original)):
                with self.assertRaises(ValueError):
                    self.official_update(stage,**bindings).preview(state)
            for mutate in (
                lambda a: container(a,"webui","account")["env"][-1].update(secretRef="wrong"),
                lambda a: container(a,"webui","chat")["env"].append(dict(name="EXTRA",secretRef="nas-rw-password")),
                lambda a: a["webui"]["properties"]["configuration"]["secrets"][-1].update(keyVaultUrl="https://wrong.invalid"),
                lambda a: a["webui"]["properties"]["configuration"]["identitySettings"][-1].update(lifecycle="All"),
                lambda a: a["webui"]["properties"]["template"]["volumes"][-1]["secrets"][0].update(path="wrong"),
                lambda a: a["webui"]["identity"]["userAssignedIdentities"][role].update(principalId="unexpected"),
            ):
                drift = deepcopy(enabled)
                mutate(drift)
                with self.assertRaises(ValueError):
                    rollback.preview(drift)
            with self.assertRaises(ValueError):
                self.official_update("account",OFFICIAL_RELEASE_BASE=pin).preview(enabled)
            changed = json.loads(raw)
            changed["scope"] = "/fixture/wider"
            with self.assertRaises(ValueError):
                self.official_update("nas-rw",OFFICIAL_RELEASE_BASE=pin,NAS_RW_BINDING=json.dumps(changed))

    def test_official_account_review_receipt(self):
        self.advance("inference")
        self.advance("webui")
        publication = {"api":"d2"*32,"webui":"d3"*32,"documents":"d4"*32}
        new_pin = json.dumps({"inference":IMAGES["api"],"account":IMAGES["api"],"chat":IMAGES["webui"]})

        def read(sub,kind,path=""):
            app=self.apps[kind]
            if path:
                return {"properties":{"active":True,"healthState":"Healthy","trafficWeight":100,
                    "template":deepcopy(app["properties"]["template"])}}
            return deepcopy(app)

        def az(*args):
            if args[0]=="account":
                return {"id":SUB}
            self.assertEqual(args[0],"identity")
            role=args[args.index("--name")+1].removeprefix("hhc-ai-api-")
            ids={"runtime":prior.MCP_IDS,"caller-webui":prior.CALLER_IDS,"webui-mcp":prior.MCP_IDS,
                 "nas-files":json.loads(self.protected["NAS_BINDING"])}[role]
            return dict(id=n.files.identity(SUB,role),**ids)

        original=deepcopy(self.apps)

        def apply(url,body):
            self.assertEqual(url,n.url(SUB,"webui"))
            self.assertEqual(set(body["properties"]),{"template"})
            p=self.apps["webui"]["properties"]
            p["template"]=deepcopy(body["properties"]["template"])
            p["latestReadyRevisionName"]=p["latestRevisionName"]="hhc-webui--next"
            self.assertEqual(self.apps["inference"],original["inference"])
            self.assertEqual(container(self.apps,"webui","chat"),container(original,"webui","chat"))

        receipt="\n".join(n.ui.image(k,publication[n.ui.KINDS[k]]) for k in ("account","document-worker","chat"))
        with patch.dict(os.environ,dict(self.protected,STAGE="native-official-account",REVIEWED="",OFFICIAL_RELEASE_BASE=new_pin)), \
             patch.object(n,"read",read), patch.object(n.b,"az",az), patch.object(n.files,"patch",side_effect=apply) as write, \
             patch.object(n.Path,"read_text",lambda p:prior.SHA if p.name=="revision" else receipt), \
             redirect_stdout(io.StringIO()) as out:
            n.main()
            digest=out.getvalue().strip().split()[-1]
            self.assertRegex(digest,"^[0-9a-f]{64}$")
            os.environ["REVIEWED"]="0"*64
            with self.assertRaises(ValueError):
                n.main()
            write.assert_not_called()
            os.environ["REVIEWED"]=digest
            n.main()
            write.assert_called_once()
        self.assertEqual(container(self.apps,"webui","account")["image"],n.ui.image("account",publication["api"]))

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
