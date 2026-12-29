from copy import deepcopy
import io
import json
import os
from pathlib import Path
import unittest
from unittest.mock import patch

import test_nas_service_release as service
import usage_release as u

SUB, SHA, TARGET, RUN = "fixture", "a"*40, "b"*64, "hhc-ai-api-migrate-test"
PIN = "a"*32
MCP_IDS = dict(clientId="33333333-3333-4333-8333-333333333333",
               principalId="44444444-4444-4444-8444-444444444444")
MCP_ROLE = u.files.identity(SUB, "webui-mcp")
CALLER = u.files.identity(SUB, "caller-webui")
CALLER_IDS = dict(clientId="55555555-5555-4555-8555-555555555551", principalId="66666666-6666-4666-8666-666666666666")


def apply_identity(app, body):
    # Simulate ARM populating read-only clientId/principalId on assignment.
    identity = deepcopy(app["identity"])
    ids = identity["userAssignedIdentities"]
    for key, entry in body["identity"]["userAssignedIdentities"].items():
        if entry is None:
            del ids[key]
        elif key == MCP_ROLE:
            ids[key] = MCP_IDS.copy()
    app["identity"] = identity


class Usage(unittest.TestCase):
    def setUp(self):
        pinned = patch.object(u, "USAGE", TARGET)
        pinned.start()
        self.addCleanup(pinned.stop)
        f = service.Service()
        self.addCleanup(f.doCleanups)
        f.setUp()
        f.target = u.nas.RO_BASE
        staff = f.plan(f.plan(f.personal, u.nas.GLOBAL)[2], u.nas.STAFF)[2]
        ro = f.plan(staff, u.nas.DEPLOY)[2]
        f.target = u.ACCOUNT
        web = f.plan(ro, u.nas.ACCOUNT)[2]
        self.bindings = f.base.b, dict(f.x, guide=f.guide)
        web_p = web["properties"]
        web_p["managedEnvironmentId"] = u.environment_id(SUB)
        account, chat, _ = web_p["template"]["containers"]
        web["identity"]["userAssignedIdentities"][CALLER] = CALLER_IDS.copy()
        account["env"].extend([dict(name="DOCUMENT_STORAGE", value="hhcaidocuments"),
                               dict(name="AZURE_CLIENT_ID", value=CALLER_IDS["clientId"]),
                               dict(name="HHC_AI_URL", value="https://hhc-ai-api.internal.test.region.azurecontainerapps.io"),
                               dict(name="AI_WEBUI_TOKEN", secretRef="chat")])
        del chat["args"]
        chat["env"].extend(dict(name=k, value=v) for k, v in dict(
            UVICORN_WORKERS="1", HOST="127.0.0.1", OPENAI_API_BASE_URLS="http://127.0.0.1:8082", OPENAI_API_KEYS="local-only",
            ENABLE_DIRECT_CONNECTIONS="false", ENABLE_OPENAI_API_PASSTHROUGH="false",
            ENABLE_OLLAMA_API="false", ENABLE_TOOL_SERVERS="false", ENABLE_TOOLS="false",
            USER_PERMISSIONS_CHAT_TEMPORARY_ENFORCED="true", USER_PERMISSIONS_CHAT_SHARE="false",
            ENABLE_MEMORIES="false", ENABLE_ADMIN_CHAT_ACCESS="false",
            ENABLE_WEB_SEARCH="false", USER_PERMISSIONS_FEATURES_WEB_SEARCH="false", ENABLE_PLUGINS="false",
            ENABLE_FUNCTIONS="false", ENABLE_TETHER="false", USER_PERMISSIONS_CHAT_FILE_UPLOAD="false",
            USER_PERMISSIONS_CHAT_WEB_UPLOAD="false", ENABLE_CODE_EXECUTION="false", ENABLE_CODE_INTERPRETER="false",
            USER_PERMISSIONS_FEATURES_CODE_INTERPRETER="false", ENABLE_AUTOMATIONS="false",
            ENABLE_IMAGE_GENERATION="false", ENABLE_VIDEO_GENERATION="false").items())
        chat["env"].append(dict(name=u.worker.MODE,value='{"function_calling":"legacy"}'))
        chat["env"].append(dict(name="DEFAULT_MODEL_METADATA", value='{"capabilities":{"builtin_tools":false,"vision":false,"file_upload":false}}'))
        ingress = dict(web_p["configuration"]["ingress"], targetPort=8080, fqdn="hhc-ai-api.internal.test.region.azurecontainerapps.io")
        env = [dict(name=k, value=v) for k, v in dict(AI_ROUTES_JSON="{}",
               AI_OPENAI_MONTHLY_MICROS="10000000", AI_AZURE_MONTHLY_MICROS="5000000").items()]
        env.append(dict(name="AI_WEBUI_TOKEN",secretRef="webui"))
        inference = dict(name="inference", image=u.ui.image("inference", u.INFERENCE_BASE), env=env)
        cfg = dict(activeRevisionsMode="Single", ingress=ingress,
                   secrets=[dict(web_p["configuration"]["secrets"][0], name="webui")], registries=[])
        props = dict(web_p, latestRevisionName="hhc-ai-api--test", latestReadyRevisionName="hhc-ai-api--test",
                     configuration=cfg, template=dict(containers=[inference], scale=dict(minReplicas=1, maxReplicas=2)))
        self.apps = dict(webui=web, inference=dict(id=u.b.resource_id(SUB, "inference"),
                         identity=web["identity"], properties=props))
        role = u.files.identity(SUB, "migrate")
        jobcfg = dict(triggerType="Manual", replicaTimeout=120, replicaRetryLimit=0,
                      manualTriggerConfig=dict(parallelism=1, replicaCompletionCount=1),
                      secrets=[dict(name="database", identity=role,
                           keyVaultUrl=u.files.VAULT+"hhc-ai-api-migrate-database-url/"+PIN)])
        self.job = dict(id=u.b.resource_id(SUB, "migrate"),
                        identity=dict(type="UserAssigned", userAssignedIdentities={role:{}}),
                        properties=dict(configuration=jobcfg, provisioningState="Succeeded",environmentId=u.environment_id(SUB),
                            template=dict(containers=[dict(name="migrate", image=u.ui.image("inference", u.JOB),
                                args=["migrate"], env=[dict(name="AI_DATABASE_URL", secretRef="database")])])))
        self.runs = {"value":[]}
        env = patch.dict(os.environ, ROUTES="{}")
        env.start()
        self.addCleanup(env.stop)

    def migration(self, execution=""):
        return u.migration(SUB, self.job, self.runs, TARGET, PIN, execution)

    def test_migration_is_single_and_pinned(self):
        job = deepcopy(self.job)
        template = self.migration()
        self.assertEqual(self.job, job)
        self.assertEqual(template["containers"][0]["image"], u.ui.image("inference", TARGET))
        run = dict(name=RUN, properties=dict(status="Succeeded", endTime="now", template=template))
        self.runs["value"].append(run)
        self.migration(RUN)
        for invalid in ("", RUN+"-wrong"):
            with self.assertRaises(ValueError):
                self.migration(invalid)
        for item, change in [(run["properties"], dict(status="Running")),
                             (template["containers"][0], dict(args=["report"])),
                             (self.job["properties"]["configuration"], dict(replicaRetryLimit=1)),
                             (self.runs, dict(nextLink="unknown"))]:
            with patch.dict(item, change), self.assertRaises(ValueError):
                self.migration(RUN)

    def preview(self, stage):
        proof = {"execution":RUN} if stage == "usage-inference" else None
        return u.preview(self.apps, SUB, stage, SHA, TARGET, self.bindings, proof)

    def test_reversible_stages(self):
        before = deepcopy(self.apps)
        with self.assertRaises(ValueError):
            self.preview("usage-webui")
        for stage in ("usage-inference", "usage-webui", "usage-webui-rollback", "usage-inference-rollback"):
            _, body = self.preview(stage)
            kind = u.STAGES[stage][0]
            self.assertEqual(list(body["properties"]), ["template"])
            self.apps[kind]["properties"].update(body["properties"])
            if stage == "usage-webui":
                with self.assertRaises(ValueError):
                    self.preview("usage-inference-rollback")
                chat = self.apps[kind]["properties"]["template"]["containers"][1]
                self.assertEqual(chat["env"][-1], u.FORWARD)
            with self.assertRaises(ValueError):
                self.preview(stage)
        self.assertEqual(before, self.apps)

    def test_short_origin_cannot_start_the_bridge(self):
        p = self.apps["webui"]["properties"]
        env = u.files.index(p["template"]["containers"][0]["env"])
        env["HHC_AI_URL"]["value"] = "https://hhc-ai-api.internal"
        self.apps["inference"]["properties"]["configuration"]["ingress"]["fqdn"] = "hhc-ai-api.internal"
        with self.assertRaises(ValueError):
            self.preview("usage-inference")

    def test_reject_drift(self):
        web = self.apps["webui"]["properties"]
        chat = web["template"]["containers"][1]
        for bad in (u.FORWARD, dict(name="HTTP_PROXY", value="external"), dict(name="OPENAI_API_BASE_URL", value="x")):
            with patch.dict(chat, env=chat["env"]+[bad]), self.assertRaises(ValueError):
                self.preview("usage-inference")
        with patch.dict(u.files.index(chat["env"])["OPENAI_API_BASE_URLS"], value="https://external"), self.assertRaises(ValueError):
            self.preview("usage-inference")
        with patch.dict(os.environ, ROUTES='{"unexpected":1}'), self.assertRaises(ValueError):
            self.preview("usage-inference")
        c = self.apps["inference"]["properties"]["template"]["containers"][0]
        with patch.dict(c, env=c["env"]+[dict(name="AI_BUDGET_JSON", value="{}")]), self.assertRaises(ValueError):
            self.preview("usage-inference")

    def upgrade_worker_api(self):
        stage = "worker-inference"
        args = (self.apps, SUB, stage, SHA, "e"*64, self.bindings)
        with self.assertRaises(ValueError):
            u.preview(*args, None)
        with self.assertRaises(ValueError):
            self.worker_plan(u.worker.DEPLOY)
        _, body = u.preview(*args, {"execution": RUN})
        self.apps["inference"]["properties"].update(body["properties"])

    def worker_plan(self, stage, usage=TARGET, version=PIN, new="e"*64):
        change = u.worker.Transition(stage, SUB, new, json.dumps(dict(usageDigest=usage, version=version)))
        return u.preview(self.apps, SUB, stage, SHA, new, self.bindings, None, change)

    def test_worker_requires_completed_usage_release_and_exact_binding(self):
        for raw in ("{}", '{"version":"1","version":"1"}',
                    json.dumps(dict(usageDigest=TARGET, version="latest")),
                    json.dumps(dict(usageDigest="e"*64, version=PIN)),
                    json.dumps(dict(usageDigest=TARGET, version=PIN, vault="foreign"))):
            with self.assertRaises(ValueError):
                u.worker.Transition(u.worker.DEPLOY, SUB, "e"*64, raw)
        for stage in ("usage-inference", "usage-webui"):
            with self.assertRaises(ValueError):
                self.worker_plan(u.worker.DEPLOY)
            _, patch_body = self.preview(stage)
            self.apps[u.STAGES[stage][0]]["properties"].update(patch_body["properties"])
        self.upgrade_worker_api()
        with self.assertRaises(ValueError):
            self.worker_plan(u.worker.DEPLOY, usage="a"*64)
        review, _ = self.worker_plan(u.worker.DEPLOY)
        self.assertNotEqual(review, self.worker_plan(u.worker.DEPLOY, version="b"*32)[0])

    def test_worker_delta_rejects_shared_credentials_and_restores_exact_usage_state(self):
        for stage in ("usage-inference", "usage-webui"):
            _, body = self.preview(stage)
            self.apps[u.STAGES[stage][0]]["properties"].update(body["properties"])
        self.upgrade_worker_api()
        before = deepcopy(self.apps)
        p = self.apps["webui"]["properties"]
        def apply(stage):
            _, body = self.worker_plan(stage)
            delta = body["properties"]
            p["configuration"].update(delta.get("configuration", {}))
            if "template" in delta:
                p["template"] = delta["template"]
            return set(delta)
        self.assertEqual(apply(u.worker.DEPLOY), {"configuration", "template"})
        secret = p["configuration"]["secrets"][-1]
        self.assertEqual(secret, dict(name="worker-token", identity=u.files.identity(SUB, "caller-webui"),
                                     keyVaultUrl=u.files.VAULT+"hhc-webui-worker-token/"+PIN))
        account, chat, documents = p["template"]["containers"]
        self.assertEqual(account["env"][-1], u.worker.ENV)
        self.assertEqual([chat, documents], before["webui"]["properties"]["template"]["containers"][1:])
        for container in (chat, documents, account):
            for entry in (dict(name="ALIAS", secretRef="worker-token"), dict(name="HHC_WORKER_TOKEN", value="unsafe")):
                with patch.dict(container, env=container.get("env", [])+[entry]), self.assertRaises(ValueError):
                    self.worker_plan(u.worker.ROLLBACK)
        for wrong in (dict(identity="wrong"), dict(keyVaultUrl="wrong"), dict(value="inline")):
            with patch.dict(secret, wrong), self.assertRaises(ValueError):
                self.worker_plan(u.worker.ROLLBACK)
        with self.assertRaises(ValueError):
            self.worker_plan(u.worker.CLEANUP)
        self.assertEqual(apply(u.worker.ROLLBACK), {"template"})
        self.assertEqual(p["template"], before["webui"]["properties"]["template"])
        self.assertEqual(apply(u.worker.CLEANUP), {"configuration"})
        self.assertEqual(self.apps, before)

    @patch.object(u.worker, "BOUND_IMAGE", "e"*64)
    def test_refresh_requires_bound_pair_and_pinned_version(self):
        for stage in ("usage-inference", "usage-webui"):
            _, body = self.preview(stage)
            self.apps[u.STAGES[stage][0]]["properties"].update(body["properties"])
        self.upgrade_worker_api()
        with self.assertRaises(ValueError):
            self.worker_plan(u.worker.REFRESH, new="f"*64)
        _, body = self.worker_plan(u.worker.DEPLOY)
        web = self.apps["webui"]["properties"]
        web["configuration"].update(body["properties"]["configuration"])
        web["template"] = body["properties"]["template"]
        chat_env = u.files.index(u.files.index(web["template"]["containers"])["chat"]["env"])
        for k in ("ENABLE_ADMIN_CHAT_ACCESS", "USER_PERMISSIONS_CHAT_SHARE", u.worker.TEMPORARY):
            with patch.dict(chat_env[k], value="false" if k == u.worker.TEMPORARY else "true"), self.assertRaises(ValueError):
                self.worker_plan(u.worker.REFRESH, new="f"*64)
        for stage, args in [(u.worker.REFRESH, {}), (u.worker.REVERT, {"new":"f"*64}),
                            (u.worker.REFRESH, {"new":"f"*64, "version":"b"*32})]:
            with self.assertRaises(ValueError):
                self.worker_plan(stage, **args)
        for name in ("webui", "inference"):
            container = self.apps[name]["properties"]["template"]["containers"][0]
            with patch.dict(container, image=u.ui.image(container["name"], "f"*64)), self.assertRaises(ValueError):
                self.worker_plan(u.worker.REFRESH, new="f"*64)

    def test_mcp_only_current_revision_can_cleanup(self):
        live = dict(name="current", properties=dict(active=True))
        prior = dict(name="previous", properties=dict(active=False))
        u.mcp.only_current(dict(value=[live, prior]), "current")
        for bad in (dict(value=[live], nextLink="next"), dict(value=[]), dict(value=[prior]),
                    dict(value=[live, dict(prior, properties={})]),
                    dict(value=[live, dict(prior, properties=dict(active=True))])):
            with self.assertRaises(ValueError):
                u.mcp.only_current(bad, "current")

    @patch.object(u.worker, "BOUND_IMAGE", "e"*64)
    def test_mcp_pins_and_projection(self):
        for stage in ("usage-inference", "usage-webui"):
            _, body = self.preview(stage)
            self.apps[u.STAGES[stage][0]]["properties"].update(body["properties"])
        self.upgrade_worker_api()
        _, body = self.worker_plan(u.worker.DEPLOY)
        web = self.apps["webui"]["properties"]
        web["configuration"].update(body["properties"]["configuration"])
        web["template"] = body["properties"]["template"]
        account, chat, _ = web["template"]["containers"]
        flags = u.files.index(chat["env"])
        flags[u.worker.TEMPORARY]["value"] = "false"
        worker = json.dumps(dict(usageDigest=TARGET, version=PIN))
        pins = {k: str(i)*32 for i, k in enumerate(u.mcp.NAMES, 1)}
        pins.update(MCP_IDS)
        raw = json.dumps(pins)
        target = "6"*64

        def plan(stage=u.mcp.DEPLOY, values=raw):
            change = u.worker.Transition(stage, SUB, target, worker, values)
            return u.preview(self.apps, SUB, stage, SHA, target, self.bindings, None, change)

        with self.assertRaises(ValueError):
            plan()  # old account
        account["image"] = u.ui.image("account", u.mcp.BASE)
        with patch.dict(account, command=["override"]), self.assertRaises(ValueError):
            plan()
        for invalid in ("", "{}", "[]", raw[:-1]+',"catalog":"'+PIN+'"}',
                        json.dumps(dict(pins, canva=PIN)), json.dumps(dict(pins, catalog="latest")),
                        json.dumps(dict(pins, principalId=None)),
                        json.dumps(dict(pins, clientId=MCP_IDS["principalId"])),
                        json.dumps(dict(pins, clientId=self.bindings[0]["clientId"])),
                        json.dumps(dict(pins, catalog=None)), json.dumps(dict(pins, catalog="A"*32))):
            with self.assertRaises(ValueError):
                plan(values=invalid)
        with self.assertRaises(ValueError):
            plan(u.worker.SOUL)
        for digest in (u.mcp.BASE, u.worker.BOUND_IMAGE, u.worker.VIEW_IMAGE):
            with self.assertRaises(ValueError):
                u.worker.Transition(u.mcp.DEPLOY, SUB, digest, worker, raw)
        for key in ("ENABLE_TOOLS", "ENABLE_ADMIN_CHAT_ACCESS", "ENABLE_MEMORIES", u.worker.TEMPORARY):
            with patch.dict(flags[key], value="true"), self.assertRaises(ValueError):
                plan()
        before = deepcopy(self.apps)
        review, body = plan()
        self.assertNotEqual(review, plan(values=json.dumps(dict(pins, catalog=PIN)))[0])
        changed = dict(pins, clientId="55555555-5555-4555-8555-555555555555")
        self.assertNotEqual(review, plan(values=json.dumps(changed))[0])
        self.assertEqual(before, self.apps)
        applied = body["properties"]
        self.assertEqual(set(applied), {"configuration", "template"})
        self.assertEqual(set(applied["configuration"]), {"secrets", "identitySettings"})
        existing = {k: {} for k in before["webui"]["identity"]["userAssignedIdentities"]}
        self.assertEqual(body["identity"], dict(type="UserAssigned", userAssignedIdentities={**existing, MCP_ROLE:{}}))
        apply_identity(self.apps["webui"], body)
        web["configuration"].update(applied["configuration"])
        web["template"] = applied["template"]
        refs = web["configuration"]["secrets"]
        expected = deepcopy(before["webui"]["properties"])
        expected["configuration"]["identitySettings"].append(dict(identity=MCP_ROLE, lifecycle="None"))
        for key, name in u.mcp.NAMES.items():
            expected["configuration"]["secrets"].append(dict(name=name,
                identity=MCP_ROLE,
                keyVaultUrl=u.files.VAULT+"hhc-webui-mcp-"+key+"/"+pins[key]))
        expected["template"]["volumes"].append(dict(name="hhc-mcp", storageType="Secret",
            secrets=[dict(secretRef="mcp-catalog", path="catalog.json"),
                     dict(secretRef="mcp-google", path="google-client-secret"),
                     dict(secretRef="mcp-onedrive", path="onedrive-client-secret")]))
        a = expected["template"]["containers"][0]
        a["image"] = u.ui.image("account", target)
        a["volumeMounts"].append(dict(volumeName="hhc-mcp", mountPath="/run/secrets/hhc-mcp"))
        a["env"].extend([dict(name="HHC_MCP_DATABASE_URL", secretRef="mcp-database-url"),
                         dict(name="HHC_MCP_DATA_KEY", secretRef="mcp-data-key")])
        self.assertEqual(web, expected)
        for stage in (u.mcp.DEPLOY, u.mcp.CLEANUP):
            with self.assertRaises(ValueError):
                plan(stage)
        with self.assertRaises(ValueError):
            plan(u.mcp.ROLLBACK, json.dumps(dict(pins, catalog=PIN)))
        settings = web["configuration"]["identitySettings"]
        setting = settings[-1]
        with patch.dict(web["configuration"], identitySettings=settings[:-1]), self.assertRaises(ValueError):
            plan(u.mcp.ROLLBACK)
        with patch.dict(web["configuration"], identitySettings=settings+[setting]), self.assertRaises(ValueError):
            plan(u.mcp.ROLLBACK)
        with patch.dict(settings[0], lifecycle="Main"), self.assertRaises(ValueError):
            plan(u.mcp.ROLLBACK)
        worker_ref = u.files.index(refs)["worker-token"]
        with patch.dict(worker_ref, identity=MCP_ROLE), self.assertRaises(ValueError):
            plan(u.mcp.ROLLBACK)
        settings.reverse()
        for wrong in (dict(lifecycle="All"), dict(lifecycle="Main"), dict(identity=u.files.identity(SUB, "nas-files"))):
            with patch.dict(setting, wrong), self.assertRaises(ValueError):
                plan(u.mcp.ROLLBACK)
        mcp_role = self.apps["webui"]["identity"]["userAssignedIdentities"][MCP_ROLE]
        for key in MCP_IDS:
            with patch.dict(mcp_role, {key:self.bindings[0][key]}), self.assertRaises(ValueError):
                plan(u.mcp.ROLLBACK)
        for bad in (dict(identity=u.files.identity(SUB, "caller-webui")),
                    dict(identity=u.files.identity(SUB, "nas-files")), dict(keyVaultUrl="foreign"), dict(value="inline")):
            with patch.dict(refs[-1], bad), self.assertRaises(ValueError):
                plan(u.mcp.ROLLBACK)
        template = web["template"]
        for container in template["containers"]:
            for entry in (dict(name="ALIAS", secretRef="mcp-google"), dict(name="HHC_MCP_DATA_KEY", value="x")):
                with patch.dict(container, env=container.get("env", [])+[entry]), self.assertRaises(ValueError):
                    plan(u.mcp.ROLLBACK)
        with patch.dict(template["containers"][1], volumeMounts=[u.mcp.MOUNT]), self.assertRaises(ValueError):
            plan(u.mcp.ROLLBACK)
        with patch.dict(template["scale"], secretRef="mcp-data-key"), self.assertRaises(ValueError):
            plan(u.mcp.ROLLBACK)
        mounted = template["volumes"][-1]["secrets"]
        with patch.dict(mounted[1], path="other"), self.assertRaises(ValueError):
            plan(u.mcp.ROLLBACK)
        mounted.reverse()
        _, rollback = plan(u.mcp.ROLLBACK)
        self.assertEqual(set(rollback), {"properties"})
        self.assertEqual(set(rollback["properties"]), {"template"})
        web.update(rollback["properties"])
        self.assertEqual(web["template"], before["webui"]["properties"]["template"])
        with self.assertRaises(ValueError):
            self.worker_plan(u.worker.UNDO_SOUL, new=u.mcp.BASE)
        with patch.dict(setting, lifecycle="All"), self.assertRaises(ValueError):
            plan(u.mcp.CLEANUP)
        _, cleanup = plan(u.mcp.CLEANUP)
        self.assertEqual(cleanup["identity"], dict(type="UserAssigned", userAssignedIdentities={**existing, MCP_ROLE:None}))
        apply_identity(self.apps["webui"], cleanup)
        self.assertEqual(set(cleanup["properties"]), {"configuration"})
        web["configuration"].update(cleanup["properties"]["configuration"])
        self.assertEqual(before, self.apps)

    @patch.object(u.mcp, "BASE", "7"*64)
    @patch.object(u.worker, "BOUND_IMAGE", "e"*64)
    @patch.object(u.worker, "HISTORY_IMAGE", "f"*64)
    @patch.object(u.worker, "SESSION_IMAGE", "9"*64)
    @patch.object(u.worker, "VIEW_IMAGE", "8"*64)
    def test_enforce_preview_and_exact_execution(self):
        base, ro = self.bindings
        env = dict(SUBSCRIPTION=SUB, GITHUB_SHA=SHA, PINS=json.dumps(dict.fromkeys(u.b.PINS, PIN)),
                   NAS_BINDING=json.dumps(base), NAS_RO_BINDING=json.dumps({k:v for k,v in ro.items() if k!="guide"}),
                   NAS_GUIDE=ro["guide"], STAGE="usage-migrate", MIGRATION_EXECUTION="", REVIEWED="")
        posts = []
        live_role = dict(id=MCP_ROLE, **MCP_IDS)
        def call(*args):
            if args[0]=="account":
                return dict(id=SUB)
            if args[0]=="identity":
                if "hhc-ai-api-webui-mcp" in args:
                    return live_role
                return dict(id=u.files.identity(SUB,"nas-files"), **base)
            url=args[args.index("--url")+1]
            if "post" in args:
                body=json.loads(args[-1])
                posts.append(body)
                self.runs["value"].append(dict(name=RUN, properties=dict(status="Succeeded",endTime="now",template=body)))
                return dict(name=RUN)
            if "/executions?" in url:
                return deepcopy(self.runs)
            if "/jobs/" in url:
                return deepcopy(self.job)
            app=self.apps["webui" if "hhc-webui" in url else "inference"]
            if "/revisions?" in url:
                return dict(value=[dict(name=app["properties"]["latestReadyRevisionName"], properties=dict(active=True))])
            if "/revisions/" in url:
                return dict(properties=dict(template=app["properties"]["template"],healthState="Healthy",active=True,trafficWeight=100))
            return deepcopy(app)
        receipt = "\n".join(u.ui.image(k,v*64) for k,v in zip(("account","chat","document-worker"),"bcd"))
        def read(path):
            return SHA if path.name=="revision" else receipt
        with patch.object(u.nas, "PREFIX_HASH", service.sha(ro["prefix"])), patch.object(u, "az", call), \
             patch.object(Path,"read_text",read), patch.object(u.files,"patch") as change:
            def invoke():
                with patch.dict(os.environ,env), patch("sys.stdout",new_callable=io.StringIO) as out:
                    u.main()
                    self.assertNotIn(base["relay"],out.getvalue())
                    return next(line.split()[-1] for line in out.getvalue().splitlines() if line.startswith("Review SHA256"))
            digest=invoke()
            self.assertFalse(posts)
            env["REVIEWED"]="wrong"
            with self.assertRaises(ValueError):
                invoke()
            self.assertFalse(posts)
            env["REVIEWED"]=digest
            invoke()
            self.assertEqual(len(posts),1)
            with self.assertRaises(ValueError):
                invoke()
            self.assertEqual(len(posts),1)
            env.update(REVIEWED="",STAGE="usage-inference",MIGRATION_EXECUTION=RUN)
            env["REVIEWED"]=invoke()
            change.assert_not_called()
            old=self.apps["inference"]["properties"]
            def replace(url,body):
                old.update(body["properties"],latestRevisionName="hhc-ai-api--next",latestReadyRevisionName="hhc-ai-api--next")
            change.side_effect=replace
            invoke()
            change.assert_called_once()

            # The worker publication must upgrade the private API before the sidecar.
            web = self.apps["webui"]["properties"]
            def update_web(url, body):
                self.assertIn("hhc-webui", url)
                delta = body["properties"]
                if "identity" in body:
                    apply_identity(self.apps["webui"], body)
                web["configuration"].update(delta.get("configuration", {}))
                if "template" in delta:
                    rev = "hhc-webui--next" + str(change.call_count)
                    web.update(template=delta["template"], latestReadyRevisionName=rev, latestRevisionName=rev)
            change.side_effect = update_web
            env.update(REVIEWED="", STAGE="usage-webui", MIGRATION_EXECUTION="")
            env["REVIEWED"] = invoke()
            invoke()
            before = deepcopy(self.apps)
            receipt = receipt.replace(TARGET, "e"*64)
            env.update(REVIEWED="", STAGE="worker-migrate")
            env["REVIEWED"] = invoke()
            self.assertEqual(len(posts), 1)
            invoke()
            self.assertEqual(len(posts), 2)
            self.assertEqual(posts[1]["containers"][0]["image"], u.ui.image("inference", "e"*64))
            env.update(REVIEWED="", STAGE="worker-inference", MIGRATION_EXECUTION=RUN)
            env["REVIEWED"] = invoke()
            def update_api(url, body):
                self.assertIn("hhc-ai-api", url)
                rev = "hhc-ai-api--worker" + str(change.call_count)
                old.update(body["properties"], latestRevisionName=rev, latestReadyRevisionName=rev)
            change.side_effect = update_api
            invoke()
            upgraded = deepcopy(self.apps["inference"])
            change.side_effect = update_web
            # Each rollback uses its corresponding forward receipt.
            for stage, published, destination in (
                (u.worker.DEPLOY, "e", None),
                (u.worker.REFRESH, "f", "f"),
                (u.worker.SESSION, "9", "9"),
                (u.worker.VIEW, "8", "8"),
                (u.worker.SOUL, "7", "7"),
                (u.mcp.DEPLOY, "6", None),
                (u.mcp.ROLLBACK, "6", None),
                (u.mcp.CLEANUP, "6", None),
                (u.worker.UNDO_SOUL, "7", "8"),
                (u.worker.UNDO_VIEW, "8", "9"),
                (u.worker.UNDO_SESSION, "9", "f"),
                (u.worker.REVERT, "f", "e"),
                (u.worker.ROLLBACK, "e", None),
                (u.worker.CLEANUP, "e", None),
            ):
                prior = change.call_count
                receipt = u.ui.image("account", published*64) + "\n" + receipt.split("\n", 1)[1]
                if destination:
                    expected = deepcopy(web["template"])
                    u.files.index(expected["containers"])["account"]["image"] = u.ui.image("account", destination*64)
                    if stage in (u.worker.REFRESH, u.worker.REVERT):
                        chat = u.files.index(expected["containers"])["chat"]
                        u.files.index(chat["env"])[u.worker.TEMPORARY]["value"] = "true" if stage == u.worker.REVERT else "false"
                    config = deepcopy(web["configuration"])
                env.update(REVIEWED="", STAGE=stage, MIGRATION_EXECUTION="", WORKER_BINDING=json.dumps(dict(usageDigest=TARGET, version=PIN)))
                env["MCP_VERSION_PINS"] = json.dumps({**dict.fromkeys(u.mcp.NAMES, PIN), **MCP_IDS}) if stage in u.mcp.STATES else ""
                if stage in u.mcp.STATES:
                    with patch.dict(env, MCP_VERSION_PINS=""), self.assertRaises(ValueError):
                        invoke()
                    for field in ("id", "clientId", "principalId"):
                        with patch.dict(live_role, {field:"wrong"}), self.assertRaises(ValueError):
                            invoke()
                if stage in (u.worker.VIEW, u.worker.UNDO_VIEW, u.worker.SOUL, u.worker.UNDO_SOUL):
                    current = u.files.index(web["template"]["containers"])
                    flags = u.files.index(current["chat"]["env"])
                    for key in (u.worker.TEMPORARY, "USER_PERMISSIONS_CHAT_SHARE", "ENABLE_ADMIN_CHAT_ACCESS"):
                        with patch.dict(flags[key], value="true"), self.assertRaises(ValueError):
                            invoke()
                    with patch.dict(current["account"], image=u.ui.image("account", "f"*64)), self.assertRaises(ValueError):
                        invoke()
                env["REVIEWED"] = invoke()
                with patch.dict(env, REVIEWED="stale"), self.assertRaises(ValueError):
                    invoke()
                self.assertEqual(change.call_count, prior)
                invoke()
                self.assertEqual(change.call_count, prior+1)
                self.assertEqual(self.apps["inference"], upgraded)
                if destination:
                    self.assertEqual(change.call_args.args[1], {"properties": {"template": expected}})
                    self.assertEqual(web["configuration"], config)
                    with patch.dict(env, REVIEWED=""), self.assertRaises(ValueError):
                        invoke()
                if stage == u.mcp.DEPLOY:
                    # The next publication updates only the API, then only the
                    # account sidecar. Both use the one immutable API receipt.
                    receipt = receipt.replace("6"*64, "5"*64)
                    self.dispatch_roundtrip(env, change, update_api, update_web, invoke)
                    change.side_effect = update_web
                    upgraded = deepcopy(self.apps["inference"])
                if stage != u.worker.CLEANUP:
                    with patch.dict(env, STAGE="worker-inference-rollback", WORKER_BINDING="", MCP_VERSION_PINS="", REVIEWED=""), self.assertRaises(ValueError):
                        invoke()
            env.update(REVIEWED="", STAGE="worker-inference-rollback", WORKER_BINDING="")
            env["REVIEWED"] = invoke()
            change.side_effect = update_api
            invoke()
            self.assertEqual(old["template"], before["inference"]["properties"]["template"])
            for key in ("configuration", "template"):
                self.assertEqual(web[key], before["webui"]["properties"][key])

    def dispatch_roundtrip(self, env, change, update_api, update_web, invoke):
        web = self.apps["webui"]["properties"]
        for dispatch, destination, out_of_order in (
            ("dispatch-inference", "5", "dispatch-webui"),
            ("dispatch-webui", "5", "dispatch-webui-rollback"),
            ("dispatch-webui-rollback", "6", "dispatch-inference-rollback"),
            ("dispatch-inference-rollback", "e", "dispatch-inference"),
        ):
            with patch.dict(env, STAGE=dispatch, REVIEWED="", DISPATCH_ACCOUNT_BASE="6"*64):
                kind = u.mcp.DISPATCH[dispatch]
                change.side_effect = update_api if kind == "inference" else update_web
                previous = deepcopy(self.apps)
                other = "webui" if kind == "inference" else "inference"
                expected = deepcopy(previous[kind]["properties"]["template"])
                name = "inference" if kind == "inference" else "account"
                u.files.index(expected["containers"])[name]["image"] = u.ui.image(name, destination*64)
                prior = change.call_count
                with patch.dict(env, STAGE=out_of_order), self.assertRaises(ValueError):
                    invoke()
                for invalid in ("", "latest", "5"*64, "e"*64, u.mcp.BASE):
                    with patch.dict(env, DISPATCH_ACCOUNT_BASE=invalid), self.assertRaises(ValueError):
                        invoke()
                for key in ("WORKER_BINDING", "MCP_VERSION_PINS", "NAS_GUIDE"):
                    with patch.dict(env, {key:""}), self.assertRaises(ValueError):
                        invoke()
                secrets = u.files.index(web["configuration"]["secrets"])
                for key in ("worker-token", "mcp-data-key", "nas-ro-password"):
                    with patch.dict(secrets[key], identity="wrong"), self.assertRaises(ValueError):
                        invoke()
                flags = u.files.index(u.files.index(web["template"]["containers"])["chat"]["env"])
                with patch.dict(flags["ENABLE_TOOLS"], value="true"), self.assertRaises(ValueError):
                    invoke()
                setting = next(x for x in web["configuration"]["identitySettings"] if x["identity"] == MCP_ROLE)
                with patch.dict(setting, lifecycle="Main"), self.assertRaises(ValueError):
                    invoke()
                env["REVIEWED"] = invoke()
                with patch.dict(env, DISPATCH_ACCOUNT_BASE="4"*64), self.assertRaises(ValueError):
                    invoke()
                self.assertEqual(change.call_count, prior)
                invoke()
                self.assertEqual(change.call_count, prior+1)
                self.assertEqual(change.call_args.args[1], {"properties":{"template":expected}})
                self.assertEqual(self.apps[other], previous[other])
                self.assertEqual(self.apps[kind]["identity"], previous[kind]["identity"])
                self.assertEqual(self.apps[kind]["properties"]["configuration"],
                                 previous[kind]["properties"]["configuration"])
                if dispatch == "dispatch-webui":
                    self.personal_roundtrip(env)
                with patch.dict(env, REVIEWED=""), self.assertRaises(ValueError):
                    invoke()

    def personal_roundtrip(self, env):
        previous = deepcopy(self.apps)
        with patch.object(u.worker,"PERSONAL_BASE","5"*64):
            for stage, destination in (("dispatch-personal-webui","4"*64),
                                       ("dispatch-personal-webui-rollback","5"*64)):
                transition = u.worker.Transition(stage,SUB,"4"*64, env["WORKER_BINDING"],
                                                 env["MCP_VERSION_PINS"],"6"*64)
                _, body = u.preview(self.apps,SUB,stage,SHA,"4"*64,self.bindings,None,transition)
                expected = deepcopy(self.apps["webui"]["properties"]["template"])
                u.files.index(expected["containers"])["account"]["image"] = u.ui.image("account",destination)
                self.assertEqual(body,{"properties":{"template":expected}})
                self.assertEqual(transition.api,"5"*64)
                self.apps["webui"]["properties"]["template"]=expected
                self.assertEqual(self.apps["inference"],previous["inference"])
                if stage == "dispatch-personal-webui":
                    self.native_roundtrip(env)
            self.assertEqual(self.apps,previous)

    def native_roundtrip(self, env):
        original=deepcopy(self.apps)
        with patch.object(u.worker,"NATIVE_ACCOUNT_BASE","4"*64):
            for stage in u.mcp.NATIVE[0],u.mcp.NATIVE[2],u.mcp.NATIVE[3],u.mcp.NATIVE[1]:
                transition=u.worker.Transition(stage,SUB,"3"*64,env["WORKER_BINDING"],env["MCP_VERSION_PINS"],"6"*64)
                kind=u.mcp.DISPATCH[stage]
                before=deepcopy(self.apps)
                _,body=u.preview(self.apps,SUB,stage,SHA,"3"*64,self.bindings,None,transition)
                expected=deepcopy(before[kind]["properties"]["template"])
                name="inference" if kind=="inference" else "account"
                u.files.index(expected["containers"])[name]["image"]=u.ui.image(name,transition.after)
                if kind=="webui":
                    chat=u.files.index(expected["containers"])["chat"]
                    mode="legacy" if stage.endswith("-rollback") else "native"
                    u.files.index(chat["env"])[u.worker.MODE]["value"]='{"function_calling":"'+mode+'"}'
                self.assertEqual(body,{"properties":{"template":expected}})
                self.apps[kind]["properties"]["template"]=expected
                other="inference" if kind=="webui" else "webui"
                self.assertEqual(self.apps[other],before[other])
                if stage == "dispatch-native-webui":
                    self.integrated_roundtrip(env)
            self.assertEqual(self.apps,original)

    def integrated_roundtrip(self, env):
        original = deepcopy(self.apps)
        categories = dict.fromkeys(("artifacts", "automations", "calendar", "canvas", "channels", "chats",
                                    "code_interpreter", "files", "image_generation", "knowledge", "memory",
                                    "models", "notes", "notifications", "skills", "subagents", "tasks", "time",
                                    "todos", "tools", "user_input", "users", "video_generation", "visualizations",
                                    "web_search"), False)
        categories.update(skills=True, memory=True)
        expected_json = {
            "DEFAULT_MODEL_METADATA": {"capabilities": {"builtin_tools": True, "vision": False, "file_upload": False},
                                       "toolIds": ["server:mcp:hhc"], "builtinTools": categories},
            "TOOL_SERVER_CONNECTIONS": [{"type": "mcp", "url": "http://127.0.0.1:8082/mcp", "path": "",
                                         "auth_type": "session", "key": "", "info": {"id": "hhc", "name": "HHC 工具"},
                                         "config": {"enable": True, "access_grants": [{"principal_type": "user",
                                                   "principal_id": "*", "permission": "read"}]}}],
            "DEFAULT_INTERFACE_SETTINGS": {"memory": False},
        }
        expected_values = {"ENABLE_PLUGINS": "true", "ENABLE_TOOL_SERVERS": "true", "ENABLE_MEMORIES": "true",
                           "ENABLE_MEMORY_BACKGROUND_REVIEW": "false",
                           "MEMORIES_USER_CHAR_LIMIT": "4096",
                           "EMBEDDING_ENGINE": "openai", "EMBEDDING_MODEL": "text-embedding-3-small",
                           "EMBEDDING_OPENAI_API_BASE_URL": "http://127.0.0.1:8082",
                           "EMBEDDING_OPENAI_API_KEY": "local-only", "EMBEDDING_BATCH_SIZE": "8",
                           **{key: json.dumps(value, ensure_ascii=False, separators=(",", ":"))
                              for key, value in expected_json.items()}}
        for stage in u.mcp.INTEGRATED:
            web = self.apps["webui"]["properties"]
            account, chat, _ = web["template"]["containers"]
            flags = u.files.index(chat["env"])

            def plan(pin="3"*64, selected=stage, old_pin=""):
                transition = u.worker.Transition(selected, SUB, "2"*64, env["WORKER_BINDING"],
                                                 env["MCP_VERSION_PINS"], old_pin, pin)
                return u.preview(self.apps, SUB, selected, SHA, "2"*64, self.bindings, None, transition)

            for invalid in ("", "latest", "2"*64, "4"*64, "6"*64, "0"*64):
                with self.assertRaises(ValueError):
                    plan(invalid)
            with self.assertRaises(ValueError):
                plan(old_pin="6"*64)
            with self.assertRaises(ValueError):
                plan(selected=u.mcp.INTEGRATED[0] if stage.endswith("-rollback") else u.mcp.INTEGRATED[1])
            with patch.dict(flags[u.worker.MODE], value='{"function_calling":"legacy"}'), self.assertRaises(ValueError):
                plan()
            for key in ("ENABLE_PLUGINS", "ENABLE_MEMORIES", "ENABLE_TOOL_SERVERS", "DEFAULT_MODEL_METADATA", "ENABLE_TOOLS", "ENABLE_FUNCTIONS", "ENABLE_TETHER",
                        "ENABLE_ADMIN_CHAT_ACCESS", "ENABLE_PERSISTENT_CONFIG"):
                with patch.dict(flags[key], value="unexpected"), self.assertRaises(ValueError):
                    plan()
            for key in expected_values.keys() - u.worker.NATIVE_BASE_ENV.keys():
                if stage.endswith("-rollback"):
                    with patch.dict(flags[key], value="unexpected"), self.assertRaises(ValueError):
                        plan()
                else:
                    with patch.dict(chat, env=chat["env"]+[dict(name=key, value="unexpected")]), self.assertRaises(ValueError):
                        plan()
            with patch.dict(account, image=u.ui.image("account", "6"*64)), self.assertRaises(ValueError):
                plan()
            api_container = self.apps["inference"]["properties"]["template"]["containers"][0]
            with patch.dict(api_container, image=u.ui.image("inference", "6"*64)), self.assertRaises(ValueError):
                plan()

            before = deepcopy(self.apps)
            _, body = plan()
            self.assertEqual(self.apps, before)
            expected = deepcopy(original["webui"]["properties"]["template"])
            if not stage.endswith("-rollback"):
                dest_account, dest_chat, _ = expected["containers"]
                dest_account["image"] = u.ui.image("account", "2"*64)
                entries = u.files.index(dest_chat["env"])
                # Existing settings keep their positions; new settings are appended in their reviewed order.
                for key in ("ENABLE_PLUGINS", "ENABLE_MEMORIES", "ENABLE_TOOL_SERVERS", "DEFAULT_MODEL_METADATA", "TOOL_SERVER_CONNECTIONS",
                            "DEFAULT_INTERFACE_SETTINGS", "ENABLE_MEMORY_BACKGROUND_REVIEW", "MEMORIES_USER_CHAR_LIMIT",
                            "EMBEDDING_ENGINE", "EMBEDDING_MODEL",
                            "EMBEDDING_OPENAI_API_BASE_URL", "EMBEDDING_OPENAI_API_KEY", "EMBEDDING_BATCH_SIZE"):
                    if key in entries:
                        entries[key]["value"] = expected_values[key]
                    else:
                        dest_chat["env"].append(dict(name=key, value=expected_values[key]))
            self.assertEqual(body, {"properties": {"template": expected}})
            web["template"] = body["properties"]["template"]
            self.assertEqual(self.apps["inference"], original["inference"])
            self.assertEqual(self.apps["webui"]["identity"], original["webui"]["identity"])
            self.assertEqual(web["configuration"], original["webui"]["properties"]["configuration"])
            with self.assertRaises(ValueError):
                plan()
            if stage == u.mcp.INTEGRATED[0]:
                self.config_roundtrip(env)
                self.memory_default_roundtrip(env)
        self.assertEqual(self.apps, original)

    @patch.object(u.worker, "INTEGRATED_ACCOUNT_BASE", "2"*64)
    def memory_default_roundtrip(self, env):
        original = deepcopy(self.apps)
        web = self.apps["webui"]["properties"]
        for stage in u.mcp.MEMORY_DEFAULT:
            account, chat, _ = web["template"]["containers"]
            flags = u.files.index(chat["env"])

            def plan(pin="3"*64, selected=stage):
                transition = u.worker.Transition(selected, SUB, "1"*64, env["WORKER_BINDING"],
                                                 env["MCP_VERSION_PINS"], native_base=pin)
                return u.preview(self.apps, SUB, selected, SHA, "1"*64, self.bindings, None, transition)

            for bad in ("", "latest", "1"*64, "2"*64, "6"*64):
                with self.assertRaises(ValueError):
                    plan(bad)
            with self.assertRaises(ValueError):
                plan(selected=u.mcp.MEMORY_DEFAULT[0] if stage.endswith("-rollback") else u.mcp.MEMORY_DEFAULT[1])
            with patch.dict(account, image=u.ui.image("account", "6"*64)), self.assertRaises(ValueError):
                plan()
            with patch.dict(flags[u.worker.MODE], value='{"function_calling":"legacy"}'), self.assertRaises(ValueError):
                plan()
            for key in (*u.worker.NATIVE_INTEGRATED_ENV, "ENABLE_TOOLS", "ENABLE_FUNCTIONS", "ENABLE_TETHER",
                        "ENABLE_ADMIN_CHAT_ACCESS", "ENABLE_PERSISTENT_CONFIG"):
                with patch.dict(flags[key], value="unexpected"), self.assertRaises(ValueError):
                    plan()
            wrong_default = '{"memory":false}' if stage.endswith("-rollback") else '{"memory":true}'
            with patch.dict(flags["DEFAULT_INTERFACE_SETTINGS"], value=wrong_default), self.assertRaises(ValueError):
                plan()
            secret = u.files.index(web["configuration"]["secrets"])["mcp-catalog"]
            with patch.dict(secret, identity="unexpected"), self.assertRaises(ValueError):
                plan()
            untouched = deepcopy(self.apps)
            _, body = plan()
            self.assertEqual(self.apps, untouched)
            expected = deepcopy(original["webui"]["properties"]["template"])
            if not stage.endswith("-rollback"):
                dest_account, dest_chat, _ = expected["containers"]
                dest_account["image"] = u.ui.image("account", "1"*64)
                u.files.index(dest_chat["env"])["DEFAULT_INTERFACE_SETTINGS"]["value"] = '{"memory":true}'
            self.assertEqual(body, {"properties": {"template": expected}})
            web["template"] = body["properties"]["template"]
            self.assertEqual(self.apps["inference"], original["inference"])
            self.assertEqual(self.apps["webui"]["identity"], original["webui"]["identity"])
            self.assertEqual(web["configuration"], original["webui"]["properties"]["configuration"])
            with self.assertRaises(ValueError):
                plan()
            if stage == u.mcp.MEMORY_DEFAULT[0]:
                self.config_roundtrip(env, account_target="1"*64)
                self.branding_roundtrip(env)
        self.assertEqual(self.apps, original)

    @patch.object(u.worker, "MEMORY_ACCOUNT_BASE", "1"*64)
    def branding_roundtrip(self, env):
        original = deepcopy(self.apps)
        web = self.apps["webui"]["properties"]
        for stage in u.mcp.BRANDING:
            account, chat, _ = web["template"]["containers"]
            flags = u.files.index(chat["env"])

            def plan(pin="3"*64, selected=stage):
                transition = u.worker.Transition(selected, SUB, "a"*64, env["WORKER_BINDING"],
                                                 env["MCP_VERSION_PINS"], native_base=pin)
                return u.preview(self.apps, SUB, selected, SHA, "a"*64, self.bindings, None, transition)

            for bad in ("", "latest", "1"*64, "6"*64, "a"*64):
                with self.assertRaises(ValueError):
                    plan(bad)
            with self.assertRaises(ValueError):
                plan(selected=u.mcp.BRANDING[0] if stage.endswith("-rollback") else u.mcp.BRANDING[1])
            with patch.dict(account, image=u.ui.image("account", "6"*64)), self.assertRaises(ValueError):
                plan()
            for key in (*u.worker.NATIVE_INTEGRATED_ENV, u.worker.MODE, "ENABLE_TOOLS", "ENABLE_FUNCTIONS",
                        "ENABLE_TETHER", "ENABLE_ADMIN_CHAT_ACCESS", "ENABLE_PERSISTENT_CONFIG"):
                with patch.dict(flags[key], value="unexpected"), self.assertRaises(ValueError):
                    plan()
            with patch.dict(flags["DEFAULT_INTERFACE_SETTINGS"], value='{"memory":false}'), self.assertRaises(ValueError):
                plan()
            for key in ("worker-token", "mcp-catalog", "mcp-data-key", "mcp-database-url", "mcp-google", "mcp-onedrive"):
                with patch.dict(u.files.index(web["configuration"]["secrets"])[key], identity="unexpected"), self.assertRaises(ValueError):
                    plan()
            untouched = deepcopy(self.apps)
            _, body = plan()
            self.assertEqual(self.apps, untouched)
            expected = deepcopy(original["webui"]["properties"]["template"])
            if not stage.endswith("-rollback"):
                u.files.index(expected["containers"])["account"]["image"] = u.ui.image("account", "a"*64)
            self.assertEqual(body, {"properties": {"template": expected}})
            web["template"] = body["properties"]["template"]
            self.assertEqual(self.apps["inference"], original["inference"])
            self.assertEqual(self.apps["webui"]["identity"], original["webui"]["identity"])
            self.assertEqual(web["configuration"], original["webui"]["properties"]["configuration"])
            with self.assertRaises(ValueError):
                plan()
            if stage == u.mcp.BRANDING[0]:
                self.config_roundtrip(env, account_target="a"*64)
                self.full_search_roundtrip(env)
        self.assertEqual(self.apps, original)

    @patch.object(u.worker, "BRANDING_ACCOUNT_BASE", "a"*64)
    @patch.object(u.worker, "FULL_ACCOUNT_BASE", "0"*64)
    def full_search_roundtrip(self, env):
        original = deepcopy(self.apps)
        web = self.apps["webui"]["properties"]
        old_chat = u.files.index(original["webui"]["properties"]["template"]["containers"])["chat"]
        meta = json.loads(u.files.index(old_chat["env"])["DEFAULT_MODEL_METADATA"]["value"])
        meta["capabilities"]["web_search"] = True
        meta["builtinTools"]["web_search"] = True
        meta["defaultFeatureIds"] = ["web_search"]
        expected_values = {
            "ENABLE_WEB_SEARCH": "true", "USER_PERMISSIONS_FEATURES_WEB_SEARCH": "true",
            "DEFAULT_MODEL_METADATA": json.dumps(meta, ensure_ascii=False, separators=(",", ":")),
            "VECTOR_DB": "pgvector", "WEB_SEARCH_ENGINE": "duckduckgo", "DDGS_BACKEND": "duckduckgo",
            "WEB_SEARCH_RESULT_COUNT": "3", "WEB_SEARCH_CONCURRENT_REQUESTS": "1", "WEB_LOADER_CONCURRENT_REQUESTS": "1",
            "WEB_FETCH_MAX_CONTENT_LENGTH": "12000", "FILE_MAX_SIZE": "8", "ENABLE_LOCAL_WEB_FETCH": "false",
            "WEB_SEARCH_TRUST_ENV": "false", "WEB_LOADER_ENGINE": "safe_web", "ENABLE_WEB_LOADER_SSL_VERIFICATION": "true",
            "WEB_LOADER_TIMEOUT": "10", "AIOHTTP_CLIENT_ALLOW_REDIRECTS": "false",
        }
        for stage in u.mcp.FULL_WEB_SEARCH:
            account, chat, document = web["template"]["containers"]
            flags = u.files.index(chat["env"])
            rollback = stage.endswith("-rollback")

            def plan(pin="3"*64, runtime="f"*64, selected=stage, runtime_base=""):
                transition = u.worker.Transition(selected, SUB, "0"*64, env["WORKER_BINDING"],
                                                 env["MCP_VERSION_PINS"], native_base=pin,
                                                 runtime_target=runtime, runtime_base=runtime_base)
                return u.preview(self.apps, SUB, selected, SHA, "0"*64, self.bindings, None, transition)

            for bad in ("", "latest", "0"*64, "a"*64, "6"*64):
                with self.assertRaises(ValueError):
                    plan(pin=bad)
            for bad in ("", "latest", u.ui.BASELINE["chat"]):
                with self.assertRaises(ValueError):
                    plan(runtime=bad)
            if rollback:
                with self.assertRaises(ValueError):
                    plan(runtime="8"*64)
            with self.assertRaises(ValueError):
                plan(runtime_base="f"*64)
            with self.assertRaises(ValueError):
                plan(selected=u.mcp.FULL_WEB_SEARCH[0] if rollback else u.mcp.FULL_WEB_SEARCH[1])
            for container in (account, chat, document):
                with patch.dict(container, image=u.ui.image(container["name"], "6"*64)), self.assertRaises(ValueError):
                    plan()
            for key in set(expected_values) | set(u.worker.NATIVE_INTEGRATED_ENV):
                if key in flags:
                    with patch.dict(flags[key], value="unexpected"), self.assertRaises(ValueError):
                        plan()
                else:
                    with patch.dict(chat, env=chat["env"]+[dict(name=key, value="unexpected")]), self.assertRaises(ValueError):
                        plan()
            with patch.dict(flags["DEFAULT_INTERFACE_SETTINGS"], value='{"memory":false}'), self.assertRaises(ValueError):
                plan()
            for key in ("USER_PERMISSIONS_CHAT_FILE_UPLOAD", "USER_PERMISSIONS_CHAT_WEB_UPLOAD", "ENABLE_CODE_INTERPRETER",
                        "ENABLE_CODE_EXECUTION", "ENABLE_AUTOMATIONS", "ENABLE_IMAGE_GENERATION", "ENABLE_VIDEO_GENERATION"):
                with patch.dict(flags[key], value="true"), self.assertRaises(ValueError):
                    plan()
            untouched = deepcopy(self.apps)
            _, body = plan()
            self.assertEqual(self.apps, untouched)
            expected = deepcopy(original["webui"]["properties"]["template"])
            if not rollback:
                dest_account, dest_chat, _ = expected["containers"]
                dest_account["image"] = u.ui.image("account", "0"*64)
                dest_chat["image"] = u.ui.image("chat", "f"*64)
                entries = u.files.index(dest_chat["env"])
                for key, value in expected_values.items():
                    if key in entries:
                        entries[key]["value"] = value
                    else:
                        dest_chat["env"].append(dict(name=key, value=value))
            self.assertEqual(body, {"properties": {"template": expected}})
            web["template"] = body["properties"]["template"]
            digest = "a"*64 if rollback else "0"*64
            runtime = u.ui.BASELINE["chat"] if rollback else "f"*64
            revision = dict(properties=dict(template=deepcopy(expected), healthState="Healthy", active=True, trafficWeight=100))
            u.files.verify_active(revision, expected, digest, chat_digest=runtime)
            for container in revision["properties"]["template"]["containers"]:
                with patch.dict(container, image=u.ui.image(container["name"], "6"*64)), self.assertRaises(ValueError):
                    u.files.verify_active(revision, expected, digest, chat_digest=runtime)
            self.assertEqual(self.apps["inference"], original["inference"])
            self.assertEqual(self.apps["webui"]["identity"], original["webui"]["identity"])
            self.assertEqual(web["configuration"], original["webui"]["properties"]["configuration"])
            with self.assertRaises(ValueError):
                plan()
            if not rollback:
                self.config_roundtrip(env, account_target="0"*64, runtime_base="f"*64)
                self.personal_files_roundtrip(env)
        self.assertEqual(self.apps, original)

    @patch.object(u.worker, "FILES_ACCOUNT_BASE", "c"*64)
    def files_main_roundtrip(self, env, invoke, change, desired):
        app = self.apps["webui"]
        base = deepcopy(app["properties"]["template"])
        # The P2 receipt's chat image must not replace the pinned P1 runtime.
        receipt = "\n".join(u.ui.image(k, v*64) for k, v in zip(("account", "chat", "document-worker"), "c8d"))
        with patch.object(Path, "read_text", lambda path: SHA if path.name == "revision" else receipt):
            for stage in u.mcp.PERSONAL_FILES:
                with patch.dict(env, STAGE=stage, REVIEWED="", WEBUI_RUNTIME_BASE="f"*64):
                    prior = change.call_count
                    for key in CALLER_IDS:
                        with patch.dict(app["identity"]["userAssignedIdentities"][CALLER], {key:"wrong"}), self.assertRaises(ValueError):
                            invoke()
                    for bad in ({"WEBUI_RUNTIME_BASE": ""}, {"MCP_CONFIG_DESIRED": desired}, {"REVIEWED": "stale"}):
                        with patch.dict(env, bad), self.assertRaises(ValueError):
                            invoke()
                    env["REVIEWED"] = invoke()
                    self.assertEqual(change.call_count, prior)
                    invoke()
                    self.assertEqual(change.call_count, prior+1)
                    if stage == u.mcp.PERSONAL_FILES[0]:
                        with patch.dict(env, STAGE=u.mcp.CONFIG, REVIEWED="", MCP_CONFIG_DESIRED=desired):
                            self.assertTrue(invoke())
                        self.vision_main_roundtrip(env, invoke, change, desired)
        self.assertEqual(app["properties"]["template"], base)

    @patch.object(u.worker, "FILES_ACCOUNT_BASE", "c"*64)
    def personal_files_roundtrip(self, env):
        original = deepcopy(self.apps)
        web = self.apps["webui"]["properties"]
        forward, reverse = u.mcp.PERSONAL_FILES
        expected = deepcopy(web["template"])
        account, chat, _ = expected["containers"]
        account["image"] = u.ui.image("account", "c"*64)
        flags = u.files.index(chat["env"])
        meta = json.loads(flags["DEFAULT_MODEL_METADATA"]["value"])
        meta["capabilities"].update(file_upload=True, file_context=True)
        flags["DEFAULT_MODEL_METADATA"]["value"] = json.dumps(meta, ensure_ascii=False, separators=(",", ":"))
        flags["USER_PERMISSIONS_CHAT_FILE_UPLOAD"]["value"] = "true"
        flags["FILE_MAX_SIZE"]["value"] = "7"
        flags["DDGS_BACKEND"]["value"] = "auto"
        extra = dict(FILE_MAX_COUNT="4", ALLOWED_FILE_EXTENSIONS="txt,md,csv,pdf,docx,pptx,xlsx",
                     RETRIEVAL_FULL_CONTEXT="true", BYPASS_EMBEDDING_AND_RETRIEVAL="true",
                     PDF_LOADER_MAX_CONTENT_BYTES="8388608", PDF_LOADER_MAX_TEXT_CHARS="120000",
                     PDF_EXTRACT_IMAGES="false", STORAGE_LOCAL_CACHE="false", STORAGE_PROVIDER="azure",
                     AZURE_STORAGE_ENDPOINT="https://hhcaidocuments.blob.core.windows.net",
                     AZURE_STORAGE_CONTAINER_NAME="webui-files", AZURE_CLIENT_ID=CALLER_IDS["clientId"])
        chat["env"].extend(dict(name=k, value=v) for k, v in extra.items())

        def plan(stage, runtime="f"*64, pin="3"*64, target="c"*64):
            change = u.worker.Transition(stage, SUB, target, env["WORKER_BINDING"], env["MCP_VERSION_PINS"],
                                         native_base=pin, runtime_base=runtime,
                                         mcp_desired=json.dumps({"catalog": "1"*32}) if stage == u.mcp.CONFIG else "")
            return u.preview(self.apps, SUB, stage, SHA, target, self.bindings, None, change)[1]

        for stage in (forward, reverse):
            current, actual, _ = web["template"]["containers"]
            for bad in ("", "latest", "8"*64, u.ui.BASELINE["chat"]):
                with self.assertRaises(ValueError):
                    plan(stage, runtime=bad)
            for kwargs in (dict(pin="8"*64), dict(target="0"*64)):
                with self.assertRaises(ValueError):
                    plan(stage, **kwargs)
            with patch.object(u.worker, "FULL_ACCOUNT_BASE", "pending"), self.assertRaises(ValueError):
                plan(stage)
            for key in ("AZURE_CLIENT_ID", "DOCUMENT_STORAGE"):
                with patch.dict(u.files.index(current["env"])[key], value="wrong"), self.assertRaises(ValueError):
                    plan(stage)
            for key in ("AZURE_STORAGE_KEY", "AZURE_CLIENT_SECRET", "MSI_ENDPOINT", "RAG_FILE_MAX_SIZE"):
                with patch.dict(actual, env=actual["env"]+[dict(name=key, secretRef="forbidden")]), self.assertRaises(ValueError):
                    plan(stage)
            for key in extra.keys() | {"DEFAULT_MODEL_METADATA", "USER_PERMISSIONS_CHAT_FILE_UPLOAD",
                                        "FILE_MAX_SIZE", "DDGS_BACKEND", "ENABLE_WEB_SEARCH", "DEFAULT_INTERFACE_SETTINGS"}:
                flags = u.files.index(actual["env"])
                change = patch.dict(flags[key], value="wrong") if key in flags else patch.dict(
                    actual, env=actual["env"]+[dict(name=key, value="wrong")])
                with change:
                    with self.assertRaises(ValueError):
                        plan(stage)
                    if stage == reverse:
                        with self.assertRaises(ValueError):
                            plan(u.mcp.CONFIG)
            before = deepcopy(self.apps)
            body = plan(stage)
            self.assertEqual(self.apps, before)
            self.assertEqual(body, {"properties": {"template": expected if stage == forward else
                                                   original["webui"]["properties"]["template"]}})
            web["template"] = body["properties"]["template"]
            with self.assertRaises(ValueError):
                plan(stage)
            if stage == forward:
                self.config_roundtrip(env, account_target="c"*64, runtime_base="f"*64)
                self.vision_roundtrip(env)
        self.assertEqual(self.apps, original)

    @patch.object(u.worker, "VISION_IMAGE", "6"*64)
    @patch.object(u.worker, "PYTHON_ACCOUNT_BASE", "b3"*32)
    @patch.object(u.worker, "PYTHON_CHAT_BASE", "b4"*32)
    @patch.object(u.worker, "PYTHON_RUNTIME", "f"*64)
    def vision_roundtrip(self, env):
        original = deepcopy(self.apps)
        api, undo_api = u.mcp.VISION_API
        ui, undo_ui = u.mcp.VISION_UI
        web = self.apps["webui"]["properties"]
        target, runtime = "6"*64, "f"*64

        def plan(stage, digest=target, pin="3"*64, base=runtime, secrets=env["MCP_VERSION_PINS"], published=""):
            transition = u.worker.Transition(stage, SUB, digest, env["WORKER_BINDING"], secrets,
                                             native_base=pin, runtime_base=base, runtime_target=published)
            return u.preview(self.apps, SUB, stage, SHA, digest, self.bindings, None, transition)[1]

        for stage, kind in ((api, "inference"), (ui, "webui"), (undo_ui, "webui"), (undo_api, "inference")):
            before = deepcopy(self.apps)
            for other in set(u.mcp.VISION) - {stage}:
                if {stage, other} != {ui, undo_api}:  # Either is valid between the two releases.
                    with self.assertRaises(ValueError):
                        plan(other)
            for bad in ("pending", "4"*64, target, runtime):
                with patch.object(u.worker, "FILES_ACCOUNT_BASE", bad), self.assertRaises(ValueError):
                    plan(stage)
            for bad in (dict(pin=""), dict(pin=target), dict(digest="c"*64), dict(digest=runtime),
                        dict(base=""), dict(base="7"*64), dict(base=u.ui.BASELINE["chat"]),
                        dict(secrets=json.dumps({**json.loads(env["MCP_VERSION_PINS"]), "catalog": "1"*32}))):
                with self.assertRaises(ValueError):
                    plan(stage, **bad)
            if stage != api:
                with self.assertRaises(ValueError):
                    plan(stage, digest="8"*64)
            account, chat, document = web["template"]["containers"]
            for container in (account, chat, document):
                with patch.dict(container, image=u.ui.image(container["name"], "7"*64)), self.assertRaises(ValueError):
                    plan(stage)
            flags = u.files.index(chat["env"])
            for key in ("ALLOWED_FILE_EXTENSIONS", "DEFAULT_MODEL_METADATA", "FILE_MAX_SIZE", "FILE_MAX_COUNT",
                        "STORAGE_PROVIDER", "AZURE_STORAGE_CONTAINER_NAME", "AZURE_CLIENT_ID", "VECTOR_DB",
                        "ENABLE_WEB_SEARCH", "DEFAULT_INTERFACE_SETTINGS", "TOOL_SERVER_CONNECTIONS", "ENABLE_TOOLS"):
                with patch.dict(flags[key], value="wrong"), self.assertRaises(ValueError):
                    plan(stage)
            expected = deepcopy(self.apps[kind]["properties"]["template"])
            if stage == api:
                expected["containers"][0]["image"] = u.ui.image("inference", target)
            elif stage == ui:
                account, chat, _ = expected["containers"]
                account["image"] = u.ui.image("account", target)
                flags = u.files.index(chat["env"])
                meta = json.loads(flags["DEFAULT_MODEL_METADATA"]["value"])
                meta["capabilities"]["vision"] = True
                flags["DEFAULT_MODEL_METADATA"]["value"] = json.dumps(meta, ensure_ascii=False, separators=(",", ":"))
                flags["ALLOWED_FILE_EXTENSIONS"]["value"] += ",png,jpg,jpeg"
            else:
                expected = original[kind]["properties"]["template"]
            body = plan(stage)
            self.assertEqual(body, {"properties": {"template": expected}})
            self.assertEqual(self.apps, before)
            self.apps[kind]["properties"].update(body["properties"])
            with self.assertRaises(ValueError):
                plan(stage)
            if stage == ui:
                self.config_roundtrip(env, account_target=target, runtime_base=runtime)
                self.browser_python_roundtrip(web["template"])
                prior = deepcopy(self.apps)
                patched = "b4"*32
                for operation in u.mcp.PYTHON_UI:
                    undo = operation.endswith("-rollback")
                    def preview(base=runtime, published=patched):
                        return plan(operation, digest="b3"*32, base=base, published=published)
                    for bad in ("", "latest", u.ui.BASELINE["chat"], runtime, target, "b3"*32):
                        with self.assertRaises(ValueError):
                            preview(published=bad)
                    for bad in ("", "latest", "af"*32):
                        with self.assertRaises(ValueError):
                            preview(base=bad)
                    if not undo:
                        with self.assertRaises(ValueError):
                            preview(base=patched)
                    for key, bad in (("VISION_IMAGE", "pending"), ("VISION_IMAGE", "b3"*32),
                                     ("VISION_IMAGE", "8"*64), ("PYTHON_RUNTIME", "pending"),
                                     ("PYTHON_RUNTIME", "8"*64)):
                        with patch.object(u.worker, key, bad), self.assertRaises(ValueError):
                            preview()
                    for item in (*web["template"]["containers"], self.apps["inference"]["properties"]["template"]["containers"][0]):
                        with patch.dict(item, image=u.ui.image(item["name"], "0"*64)), self.assertRaises(ValueError):
                            preview()
                    backend = u.files.index(web["template"]["containers"][1]["env"])["DDGS_BACKEND"]
                    self.assertEqual(backend["value"], "auto")
                    with patch.dict(backend, value="duckduckgo"), self.assertRaises(ValueError):
                        preview()
                    expected = deepcopy(web["template"])
                    expected["containers"][0]["image"] = u.ui.image("account", ("6"*64 if undo else "b3"*32))
                    expected["containers"][1]["image"] = u.ui.image("chat", runtime if undo else patched)
                    u.worker.browser_python_env(expected["containers"][1], undo, not undo)
                    delta = preview()
                    if undo:
                        self.assertEqual(preview(base=patched), delta)
                        with self.assertRaises(ValueError):
                            preview(base=patched, published="b5"*32)
                    self.assertEqual(delta, {"properties": {"template": expected}})
                    web.update(delta["properties"])
                    with self.assertRaises(ValueError):
                        preview()
                    if not undo:
                        self.config_roundtrip(env, account_target="b3"*32, runtime_base=patched, published=patched)
                        self.subagent_roundtrip(env)
                self.assertEqual(self.apps, prior)
        self.assertEqual(self.apps, original)

    def subagent_roundtrip(self, env):
        original = deepcopy(self.apps)
        target, runtime, prior_runtime = "73"*32, "57"*32, "b4"*32
        web = self.apps["webui"]["properties"]
        forward, reverse = u.mcp.SUBAGENT_UI

        def plan(stage, *, account=target, chat=runtime, base=prior_runtime, native="3"*64):
            transition = u.worker.Transition(stage, SUB, account, env["WORKER_BINDING"], env["MCP_VERSION_PINS"],
                                             native_base=native, runtime_target=chat, runtime_base=base)
            self.assertEqual(transition.api, "6"*64)
            return u.preview(self.apps, SUB, stage, SHA, account, self.bindings, None, transition)[1]

        for stage in (forward, reverse):
            undo = stage == reverse
            self.assertEqual(self.apps["inference"], original["inference"])
            before = deepcopy(self.apps)
            for key, bad in (("PYTHON_ACCOUNT_BASE", "pending"), ("PYTHON_ACCOUNT_BASE", "6"*64),
                             ("PYTHON_ACCOUNT_BASE", target), ("PYTHON_RUNTIME", "pending"),
                             ("PYTHON_CHAT_BASE", "pending"), ("PYTHON_CHAT_BASE", "f"*64),
                             ("PYTHON_CHAT_BASE", "b3"*32), ("PYTHON_CHAT_BASE", runtime),
                             ("VISION_IMAGE", "pending")):
                with patch.object(u.worker, key, bad), self.assertRaises(ValueError):
                    plan(stage)
            for bad in (dict(account="b3"*32), dict(chat=target), dict(chat=prior_runtime), dict(chat=""),
                        dict(chat="6"*64), dict(base=""), dict(base="8"*64), dict(base="f"*64), dict(native="")):
                with self.assertRaises(ValueError):
                    plan(stage, **bad)
            if undo:
                self.assertEqual(plan(stage, base=runtime), plan(stage))
            else:
                with self.assertRaises(ValueError):
                    plan(stage, base=runtime)
            account, chat, document = web["template"]["containers"]
            for item in (account, chat, document, self.apps["inference"]["properties"]["template"]["containers"][0]):
                with patch.dict(item, image=u.ui.image(item["name"], "0"*64)), self.assertRaises(ValueError):
                    plan(stage)
            flags = u.files.index(chat["env"])
            self.assertEqual(flags["DDGS_BACKEND"]["value"], "auto")
            for key in ("DDGS_BACKEND", "DEFAULT_MODEL_METADATA", "ALLOWED_FILE_EXTENSIONS",
                        "USER_PERMISSIONS_CHAT_FILE_UPLOAD", "FILE_MAX_COUNT", "STORAGE_PROVIDER",
                        "AZURE_STORAGE_CONTAINER_NAME", "ENABLE_CODE_INTERPRETER", "CODE_INTERPRETER_ENGINE",
                        "ENABLE_AUTOMATIONS", "TOOL_SERVER_CONNECTIONS", "ENABLE_WEB_SEARCH",
                        "DEFAULT_INTERFACE_SETTINGS", "VECTOR_DB"):
                with patch.dict(flags[key], value="wrong"), self.assertRaises(ValueError):
                    plan(stage)
            for container, key in ((chat, "SUBAGENTS_MAX_ASYNC"), (account, "SUBAGENTS_MODEL_IDS"),
                                   (document, "WEBUI_NATIVE_SUBAGENTS")):
                with patch.dict(container, env=(container.get("env") or [])+[dict(name=key, value="unreviewed")]), self.assertRaises(ValueError):
                    plan(stage)
            if undo:
                for key in ("ENABLE_SUBAGENTS", "USER_PERMISSIONS_FEATURES_SUBAGENTS",
                            "SUBAGENTS_MAX_CONCURRENT", "SUBAGENTS_MAX_ITERATIONS",
                            "SUBAGENTS_MAX_OUTPUT", "SUBAGENTS_MODEL_IDS"):
                    with patch.dict(flags[key], value="wrong"), self.assertRaises(ValueError):
                        plan(stage)
                with patch.dict(u.files.index(account["env"])["WEBUI_NATIVE_SUBAGENTS"], value="false"), self.assertRaises(ValueError):
                    plan(stage)
                expected = deepcopy(original["webui"]["properties"]["template"])
            else:
                expected = deepcopy(web["template"])
                a, c, _ = expected["containers"]
                a["image"] = u.ui.image("account", target)
                c["image"] = u.ui.image("chat", runtime)
                a["env"].append(dict(name="WEBUI_NATIVE_SUBAGENTS", value="true"))
                cfg = u.files.index(c["env"])
                meta = json.loads(cfg["DEFAULT_MODEL_METADATA"]["value"])
                meta["builtinTools"]["subagents"] = True
                cfg["DEFAULT_MODEL_METADATA"]["value"] = u.worker.compact(meta)
                self.assertEqual(meta["defaultFeatureIds"], ["web_search"])
                self.assertTrue(meta["builtinTools"]["code_interpreter"])
                c["env"].extend(dict(name=k, value=v) for k,v in {
                    "ENABLE_SUBAGENTS":"true", "USER_PERMISSIONS_FEATURES_SUBAGENTS":"true",
                    "SUBAGENTS_MAX_CONCURRENT":"2", "SUBAGENTS_MAX_ITERATIONS":"6", "SUBAGENTS_MAX_OUTPUT":"6000",
                    "SUBAGENTS_MODEL_IDS":"hhc-chat,gpt-6.1-terra,gpt-6.2-sol,gpt-6.3-astra",
                }.items())
            body = plan(stage)
            self.assertEqual(body, {"properties": {"template": expected}})
            self.assertEqual(self.apps, before)
            web.update(body["properties"])
            digest, runtime_digest = ("b3"*32, prior_runtime) if undo else (target, runtime)
            active = dict(properties=dict(template=deepcopy(expected), healthState="Healthy", active=True, trafficWeight=100))
            u.files.verify_active(active, expected, digest, chat_digest=runtime_digest)
            for container in active["properties"]["template"]["containers"]:
                with patch.dict(container, image=u.ui.image(container["name"], "0"*64)), self.assertRaises(ValueError):
                    u.files.verify_active(active, expected, digest, chat_digest=runtime_digest)
            with self.assertRaises(ValueError):
                plan(stage)
            if not undo:
                self.automations_roundtrip(env)
                # Config-only preserves every active P4A image, Python setting,
                # DDGS auto and mounted file/identity/policy.
                self.config_roundtrip(env, account_target=target, runtime_base=runtime, published=runtime)
                with self.assertRaises(ValueError):
                    u.worker.Transition(u.mcp.CONFIG, SUB, target, env["WORKER_BINDING"], env["MCP_VERSION_PINS"],
                                        native_base="3"*64, mcp_desired=json.dumps({"catalog":"1"*32}),
                                        runtime_base=runtime, runtime_target="8"*64)
                with self.assertRaises(ValueError):
                    u.worker.Transition(u.mcp.CONFIG, SUB, target, env["WORKER_BINDING"], env["MCP_VERSION_PINS"],
                                        native_base="3"*64, mcp_desired=json.dumps({"catalog":"1"*32}),
                                        runtime_base=runtime)
        self.assertEqual(self.apps, original)

    def test_private_admission_metadata(self):
        from check_automation_admission import check
        root = f"/subscriptions/{SUB}/resourceGroups/alive/providers/"
        meta = dict(id=root+"Microsoft.App/containerApps/account-api",revision="v1",ready="v1",
                    mode="Single",running="Running",provisioning="Succeeded",external=False,insecure=False,
                    port=8081,host=u.worker.ADMISSION_ORIGIN[8:], refs=["account-webui-private-token"],
                    urls=[u.worker.ADMISSION_VAULT+PIN],
                    identities=[root+"Microsoft.ManagedIdentity/userAssignedIdentities/account-api-identity"])
        check(meta,SUB,PIN)
        for key, bad in (("id","bad"), ("ready","old"), ("external", True), ("insecure",True),
                         ("port",8080), ("host","other.invalid"), ("refs",[]), ("urls",[u.worker.ADMISSION_VAULT]),
                         ("identities",["other"])):
            with patch.dict(meta,{key:bad}), self.assertRaises(ValueError):
                check(meta,SUB,PIN)

    def automations_roundtrip(self, env):
        original = deepcopy(self.apps)
        account, runtime = "74"*32, "58"*32
        web = self.apps["webui"]["properties"]
        version = "53"*16
        forward, rollback, cleanup = u.mcp.AUTOMATION_UI

        def plan(stage, pin=version, base="57"*32, desired=""):
            target = u.worker.Transition(stage, SUB, account, env["WORKER_BINDING"], env["MCP_VERSION_PINS"],
                            native_base="3"*64, runtime_target=runtime, runtime_base=base,
                            admission=pin, mcp_desired=desired)
            self.assertEqual(target.api, "6"*64)
            return u.preview(self.apps, SUB, stage, SHA, account, self.bindings, None, target)[1]["properties"]

        with patch.multiple(u.worker, SUBAGENT_ACCOUNT_BASE="73"*32, SUBAGENT_CHAT_BASE="57"*32):
            for stage in (forward, rollback, cleanup):
                for bad in ("", "latest", "a"*64):
                    with self.assertRaises(ValueError):
                        plan(stage, bad)
                for key in ("SUBAGENT_ACCOUNT_BASE", "SUBAGENT_CHAT_BASE"):
                    with patch.object(u.worker, key, "pending"), self.assertRaises(ValueError):
                        plan(stage)
                chat = web["template"]["containers"][1]
                flags = u.files.index(chat["env"])
                for key in ("UVICORN_WORKERS", "ENABLE_AUTOMATIONS", "ENABLE_SUBAGENTS", "STORAGE_PROVIDER",
                            "CODE_INTERPRETER_ENGINE", "DDGS_BACKEND", "DEFAULT_MODEL_METADATA"):
                    with patch.dict(flags[key], value="drift"), self.assertRaises(ValueError):
                        plan(stage)
                if stage != forward:
                    with self.assertRaises(ValueError):
                        plan(stage, "a"*32)
                if stage == rollback:
                    self.assertEqual(plan(stage), plan(stage, base=runtime))
                    for key in ("USER_PERMISSIONS_AUTOMATIONS_ALLOW_SHARING", "ENABLE_AUTOMATION_WEBHOOKS"):
                        with patch.dict(flags[key], value="true"), self.assertRaises(ValueError):
                            plan(stage)
                    config = plan(u.mcp.CONFIG, base=runtime, desired=json.dumps({"catalog":"1"*32}))
                    self.assertEqual(config["template"]["containers"][1], chat)
                delta = plan(stage)
                self.assertEqual(set(delta), {forward:{"template","configuration"},
                                               rollback:{"template"}, cleanup:{"configuration"}}[stage])
                web["configuration"].update(delta.get("configuration", {}))
                if "template" in delta:
                    web["template"] = delta["template"]
                if stage == forward:
                    account_env = u.files.index(web["template"]["containers"][0]["env"])
                    self.assertEqual(account_env["HHC_ACCOUNT_ADMISSION_TOKEN"], u.worker.ADMISSION_ENV)
                    ref = u.files.index(web["configuration"]["secrets"])["account-webui-private-token"]
                    self.assertEqual(ref["identity"],u.files.identity(SUB,"caller-webui"))
                    self.assertEqual(ref["keyVaultUrl"],u.worker.ADMISSION_VAULT+version)
                with self.assertRaises(ValueError):
                    plan(stage)
        self.assertEqual(self.apps, original)

    def browser_python_roundtrip(self, original):
        template = deepcopy(original)
        chat = u.files.index(template["containers"])["chat"]
        for enabled in (False, True):
            for key in ("CODE_EXECUTION_ENGINE", "CODE_INTERPRETER_JUPYTER_URL", "PYODIDE_INDEX_URL"):
                with patch.dict(chat, env=chat["env"]+[dict(name=key, value="unreviewed")]), self.assertRaises(ValueError):
                    u.worker.browser_python_env(deepcopy(chat), enabled, not enabled)
            for key in ("DEFAULT_MODEL_METADATA", "ALLOWED_FILE_EXTENSIONS", "ENABLE_CODE_EXECUTION",
                        "ENABLE_CODE_INTERPRETER", "USER_PERMISSIONS_FEATURES_CODE_INTERPRETER"):
                with patch.dict(u.files.index(chat["env"])[key], value="wrong"), self.assertRaises(ValueError):
                    u.worker.browser_python_env(deepcopy(chat), enabled, not enabled)
            if enabled:
                with patch.dict(u.files.index(chat["env"])["CODE_INTERPRETER_ENGINE"], value="jupyter"), self.assertRaises(ValueError):
                    u.worker.browser_python_env(deepcopy(chat), True, False)
            u.worker.browser_python_env(chat, enabled, not enabled)
            with self.assertRaises(ValueError):
                u.worker.browser_python_env(deepcopy(chat), enabled, not enabled)
            if not enabled:
                expected = deepcopy(original)
                env = u.files.index(expected["containers"])["chat"]["env"]
                flags = u.files.index(env)
                flags["ENABLE_CODE_INTERPRETER"]["value"] = "true"
                flags["USER_PERMISSIONS_FEATURES_CODE_INTERPRETER"]["value"] = "true"
                env.append(dict(name="CODE_INTERPRETER_ENGINE", value="pyodide"))
                meta = json.loads(flags["DEFAULT_MODEL_METADATA"]["value"])
                meta["capabilities"]["code_interpreter"] = True
                meta["builtinTools"]["code_interpreter"] = True
                self.assertEqual(meta["defaultFeatureIds"], ["web_search"])
                flags["DEFAULT_MODEL_METADATA"]["value"] = u.worker.compact(meta)
                self.assertEqual(template, expected)
        self.assertEqual(template, original)

    @patch.object(u.worker, "VISION_IMAGE", "6"*64)
    @patch.object(u.worker, "PYTHON_ACCOUNT_BASE", "b3"*32)
    @patch.object(u.worker, "PYTHON_CHAT_BASE", "b4"*32)
    @patch.object(u.worker, "PYTHON_RUNTIME", "f"*64)
    def vision_main_roundtrip(self, env, invoke, change, desired):
        original = deepcopy(self.apps)
        receipt = "\n".join(u.ui.image(k, v*64) for k, v in zip(("account", "chat", "document-worker"), "68d"))
        api, undo_api = u.mcp.VISION_API
        ui, undo_ui = u.mcp.VISION_UI
        with patch.object(Path, "read_text", lambda path: SHA if path.name == "revision" else receipt):
            for stage in (api, ui, undo_ui, undo_api):
                with patch.dict(env, STAGE=stage, REVIEWED=""):
                    prior = change.call_count
                    for bad in ({"WEBUI_RUNTIME_BASE": ""}, {"NATIVE_BASE": ""}, {"DISPATCH_ACCOUNT_BASE": "3"*64},
                                {"MCP_CONFIG_DESIRED": desired}, {"REVIEWED": "stale"}, {"MIGRATION_EXECUTION": RUN}):
                        with patch.dict(env, bad), self.assertRaises(ValueError):
                            invoke()
                    env["REVIEWED"] = invoke()
                    self.assertEqual(change.call_count, prior)
                    invoke()
                    self.assertEqual(change.call_count, prior+1)
                    if stage == ui:
                        with patch.dict(env, STAGE=u.mcp.CONFIG, REVIEWED="", MCP_CONFIG_DESIRED=desired):
                            self.assertTrue(invoke())
                        patched = "b4"*32
                        python_receipt = receipt.replace("6"*64, "b3"*32).replace("8"*64, patched)
                        with patch.object(Path, "read_text", lambda path: SHA if path.name == "revision" else python_receipt):
                            for operation in u.mcp.PYTHON_UI:
                                undo = operation.endswith("-rollback")
                                with patch.dict(env, STAGE=operation, REVIEWED="", WEBUI_RUNTIME_BASE=patched if undo else "f"*64):
                                    prior = change.call_count
                                    for bad in ({"WEBUI_RUNTIME_BASE": ""}, {"NATIVE_BASE": ""},
                                                {"MCP_CONFIG_DESIRED": desired}, {"REVIEWED": "stale"}):
                                        with patch.dict(env, bad), self.assertRaises(ValueError):
                                            invoke()
                                    env["REVIEWED"] = invoke()
                                    self.assertEqual(change.call_count, prior)
                                    invoke()
                                    self.assertEqual(change.call_count, prior+1)
                                    chat = u.files.index(self.apps["webui"]["properties"]["template"]["containers"])["chat"]
                                    self.assertEqual(chat["image"], u.ui.image("chat", "f"*64 if undo else patched))
                                    if not undo:
                                        with patch.dict(env, STAGE=u.mcp.CONFIG, REVIEWED="", MCP_CONFIG_DESIRED=desired):
                                            with self.assertRaises(ValueError):
                                                invoke()
                                            with patch.dict(env, WEBUI_RUNTIME_BASE=patched):
                                                self.assertTrue(invoke())
                                        self.subagent_main_roundtrip(env, invoke, change, desired)
                                        # After P4A rollback, use the P3A receipt and protected pin again.
                                        with patch.dict(env, STAGE=u.mcp.CONFIG, REVIEWED="", MCP_CONFIG_DESIRED=desired,
                                                        WEBUI_RUNTIME_BASE=patched):
                                            self.assertTrue(invoke())
                                            with patch.dict(env, WEBUI_RUNTIME_BASE="57"*32), self.assertRaises(ValueError):
                                                invoke()
                                            with patch.object(u.worker, "PYTHON_CHAT_BASE", "57"*32), self.assertRaises(ValueError):
                                                invoke()
        for kind in ("inference", "webui"):
            for key in ("latestRevisionName", "latestReadyRevisionName"):
                self.apps[kind]["properties"][key] = original[kind]["properties"][key]
        self.assertEqual(self.apps, original)

    def subagent_main_roundtrip(self, env, invoke, change, desired):
        original = deepcopy(self.apps)
        receipt = "\n".join(u.ui.image(k, v) for k,v in zip(("account", "chat", "document-worker"), ("73"*32, "57"*32, "d"*64)))
        with patch.object(Path, "read_text", lambda path: SHA if path.name == "revision" else receipt):
            for operation in u.mcp.SUBAGENT_UI:
                base = "b4"*32 if operation == u.mcp.SUBAGENT_UI[0] else "57"*32
                with patch.dict(env, STAGE=operation, REVIEWED="", WEBUI_RUNTIME_BASE=base):
                    prior = change.call_count
                    for bad in ({"WEBUI_RUNTIME_BASE": ""}, {"WEBUI_RUNTIME_BASE": "f"*64}, {"NATIVE_BASE": ""},
                                {"MCP_CONFIG_DESIRED": desired}, {"REVIEWED":"stale"}):
                        with patch.dict(env, bad), self.assertRaises(ValueError):
                            invoke()
                    env["REVIEWED"] = invoke()
                    self.assertEqual(change.call_count, prior)
                    invoke()
                    self.assertEqual(change.call_count, prior+1)
                    if operation == u.mcp.SUBAGENT_UI[0]:
                        self.automations_main_roundtrip(env, invoke, change)
                        with patch.dict(env, STAGE=u.mcp.CONFIG, REVIEWED="", MCP_CONFIG_DESIRED=desired,
                                        WEBUI_RUNTIME_BASE="57"*32):
                            self.assertTrue(invoke())
                            with patch.dict(env, WEBUI_RUNTIME_BASE="b4"*32), self.assertRaises(ValueError):
                                invoke()
        # Restore only synthetic revision names; all settings and images must match.
        for kind in ("inference", "webui"):
            for key in ("latestRevisionName", "latestReadyRevisionName"):
                self.apps[kind]["properties"][key] = original[kind]["properties"][key]
        self.assertEqual(self.apps, original)

    def automations_main_roundtrip(self, env, invoke, change):
        original = deepcopy(self.apps)
        receipt = "\n".join(u.ui.image(k, v) for k,v in zip(("account", "chat", "document-worker"), ("74"*32, "58"*32, "d"*64)))
        with patch.multiple(u.worker, SUBAGENT_ACCOUNT_BASE="73"*32, SUBAGENT_CHAT_BASE="57"*32), \
             patch.object(Path, "read_text", lambda path: SHA if path.name == "revision" else receipt):
            for stage in u.mcp.AUTOMATION_UI:
                runtime = "58"*32 if stage.endswith("-rollback") else "57"*32
                with patch.dict(env, STAGE=stage, REVIEWED="", WEBUI_RUNTIME_BASE=runtime,
                                ACCOUNT_WEBUI_PRIVATE_SECRET_VERSION="53"*16):
                    prior = change.call_count
                    for bad in ({"WEBUI_RUNTIME_BASE": ""}, {"NATIVE_BASE": ""},
                                {"ACCOUNT_WEBUI_PRIVATE_SECRET_VERSION":""}, {"REVIEWED":"stale"}):
                        with patch.dict(env,bad), self.assertRaises(ValueError):
                            invoke()
                    env["REVIEWED"] = invoke()
                    self.assertEqual(change.call_count, prior)
                    with patch.dict(env, ACCOUNT_WEBUI_PRIVATE_SECRET_VERSION="52"*16), self.assertRaises(ValueError):
                        invoke()
                    invoke()
                    self.assertEqual(change.call_count, prior+1)
        for key in ("latestRevisionName", "latestReadyRevisionName"):
            self.apps["webui"]["properties"][key] = original["webui"]["properties"][key]
        self.assertEqual(self.apps, original)

    def config_roundtrip(self, env, account_target="2"*64, runtime_base="", published=""):
        original = deepcopy(self.apps)
        web = self.apps["webui"]["properties"]
        current_pins = json.loads(env["MCP_VERSION_PINS"])
        desired = {"catalog": "1"*32, "canva-client-secret": "2"*32}
        catalog = "mcp-cat-" + "1"*12
        canva = "mcp-cva-" + "2"*12
        versioned = {**current_pins, **desired, "catalogRef": catalog}

        def plan(stage, desired_pins=desired, active_pins=current_pins, runtime=runtime_base):
            transition = u.worker.Transition(stage, SUB, account_target, env["WORKER_BINDING"], json.dumps(active_pins),
                                             native_base="3"*64, mcp_desired=json.dumps(desired_pins),
                                             runtime_base=runtime, runtime_target=published)
            return u.preview(self.apps, SUB, stage, SHA, account_target, self.bindings, None, transition)[1]

        def apply(body):
            delta = body["properties"]
            web["configuration"].update(delta.get("configuration", {}))
            if "template" in delta:
                web["template"] = delta["template"]
            self.assertEqual(self.apps["inference"], original["inference"])
            self.assertEqual(self.apps["webui"]["identity"], original["webui"]["identity"])
            self.assertEqual(web["template"]["containers"], original["webui"]["properties"]["template"]["containers"])
            self.assertEqual({k: v for k, v in web["configuration"].items() if k != "secrets"},
                             {k: v for k, v in original["webui"]["properties"]["configuration"].items() if k != "secrets"})

        for bad in ({}, {"catalog": "latest"}, {**desired, "data-key": PIN},
                    {**desired, "catalogRef": catalog}, {**desired, "canva-client-secret": None},
                    {"catalog": current_pins["catalog"]}):
            with self.assertRaises(ValueError):
                plan(u.mcp.CONFIG, bad)
        with self.assertRaises(ValueError):
            plan(u.mcp.CONFIG, desired, dict(current_pins, catalogRef="not-versioned"))
        with self.assertRaises(ValueError):
            plan(u.mcp.CONFIG, runtime="" if runtime_base else "f"*64)
        for bad in ("latest", u.ui.BASELINE["chat"], "8"*64):
            with self.assertRaises(ValueError):
                plan(u.mcp.CONFIG, runtime=bad)
        for stage in (u.mcp.CONFIG_CLEANUP, u.mcp.CONFIG_ROLLBACK, u.mcp.CONFIG_ROLLBACK_CLEANUP):
            with self.assertRaises(ValueError):
                plan(stage)
        chat = u.files.index(web["template"]["containers"])["chat"]
        interface = u.files.index(chat["env"])["DEFAULT_INTERFACE_SETTINGS"]
        for invalid in ('{}', '{"memory":"true"}', '{"memory":true,"extra":true}'):
            with patch.dict(interface, value=invalid), self.assertRaises(ValueError):
                plan(u.mcp.CONFIG)
        with patch.dict(chat, env=[entry for entry in chat["env"] if entry != interface]), self.assertRaises(ValueError):
            plan(u.mcp.CONFIG)

        for cleanup_first in (False, True):
            body = plan(u.mcp.CONFIG)
            self.assertEqual(set(body["properties"]), {"configuration", "template"})
            expected_secrets = deepcopy(original["webui"]["properties"]["configuration"]["secrets"])
            expected_secrets.extend([dict(name=catalog, identity=MCP_ROLE, keyVaultUrl=u.files.VAULT +
                                          "hhc-webui-mcp-catalog/" + desired["catalog"]),
                                     dict(name=canva, identity=MCP_ROLE, keyVaultUrl=u.files.VAULT +
                                          "hhc-webui-mcp-canva-client-secret/" + desired["canva-client-secret"])])
            self.assertEqual(body["properties"]["configuration"], {"secrets": expected_secrets})
            expected_template = deepcopy(original["webui"]["properties"]["template"])
            volume = u.files.index(expected_template["volumes"])["hhc-mcp"]
            volume["secrets"] = [dict(secretRef=catalog, path="catalog.json"),
                                 dict(secretRef=canva, path="canva-client-secret"),
                                 dict(secretRef="mcp-google", path="google-client-secret"),
                                 dict(secretRef="mcp-onedrive", path="onedrive-client-secret")]
            self.assertEqual(body["properties"]["template"], expected_template)
            apply(body)
            stale = u.files.index(web["configuration"]["secrets"])["mcp-catalog"]
            with patch.dict(stale, keyVaultUrl=u.files.VAULT + "hhc-webui-mcp-catalog/" + "9"*32), self.assertRaises(ValueError):
                plan(u.mcp.CONFIG_CLEANUP)
            if cleanup_first:
                cleanup = plan(u.mcp.CONFIG_CLEANUP)
                self.assertEqual(cleanup, {"properties": {"configuration": {"secrets": [ref for ref in expected_secrets
                                                                                        if ref["name"] != "mcp-catalog"]}}})
                apply(cleanup)
                # The updated protected snapshot can be used for future config changes.
                with self.assertRaises(ValueError):
                    plan(u.mcp.CONFIG, {"catalog": "1"*12 + "9"*20}, versioned)
                self.assertEqual(set(plan(u.mcp.CONFIG, {"catalog": "3"*32}, versioned)["properties"]),
                                 {"template", "configuration"})
            apply(plan(u.mcp.CONFIG_ROLLBACK))
            apply(plan(u.mcp.CONFIG_ROLLBACK_CLEANUP))
            self.assertEqual(web["template"], original["webui"]["properties"]["template"])
            self.assertEqual(u.files.normalized_config(web["configuration"]),
                             u.files.normalized_config(original["webui"]["properties"]["configuration"]))
            # ARM can reorder app-level references; restore the test fixture order.
            web["configuration"]["secrets"] = deepcopy(original["webui"]["properties"]["configuration"]["secrets"])
        self.assertEqual(self.apps, original)

    @patch.object(u.worker, "BOUND_IMAGE", "e"*64)
    def test_integrated_requires_reviewed_native_base(self):
        for stage in ("usage-inference", "usage-webui"):
            _, body = self.preview(stage)
            self.apps[u.STAGES[stage][0]]["properties"].update(body["properties"])
        self.upgrade_worker_api()
        _, body = self.worker_plan(u.worker.DEPLOY)
        web = self.apps["webui"]["properties"]
        web["configuration"].update(body["properties"]["configuration"])
        web["template"] = body["properties"]["template"]
        account, chat, _ = web["template"]["containers"]
        account["image"] = u.ui.image("account", u.mcp.BASE)
        u.files.index(chat["env"])[u.worker.TEMPORARY]["value"] = "false"
        worker = json.dumps(dict(usageDigest=TARGET, version=PIN))
        pins = json.dumps({**dict.fromkeys(u.mcp.NAMES, PIN), **MCP_IDS})
        mount = u.worker.Transition(u.mcp.DEPLOY, SUB, "6"*64, worker, pins)
        _, body = u.preview(self.apps, SUB, u.mcp.DEPLOY, SHA, "6"*64, self.bindings, None, mount)
        apply_identity(self.apps["webui"], body)
        web["configuration"].update(body["properties"]["configuration"])
        web["template"] = body["properties"]["template"]
        # Phase 1 has already completed in this fixture.
        account, chat, _ = web["template"]["containers"]
        account["image"] = u.ui.image("account", "3"*64)
        u.files.index(chat["env"])[u.worker.MODE]["value"] = '{"function_calling":"native"}'
        self.apps["inference"]["properties"]["template"]["containers"][0]["image"] = u.ui.image("inference", "3"*64)
        before = deepcopy(self.apps)
        base, ro = self.bindings
        env = dict(SUBSCRIPTION=SUB, GITHUB_SHA=SHA, PINS=json.dumps(dict.fromkeys(u.b.PINS, PIN)),
                   NAS_BINDING=json.dumps(base), NAS_RO_BINDING=json.dumps({k: v for k, v in ro.items() if k != "guide"}),
                   NAS_GUIDE=ro["guide"], NATIVE_BASE="3"*64, DISPATCH_ACCOUNT_BASE="",
                   WORKER_BINDING=worker, MCP_VERSION_PINS=pins, MIGRATION_EXECUTION="", REVIEWED="")
        receipt = "\n".join(u.ui.image(k, v*64) for k, v in zip(("account", "chat", "document-worker"), "2cd"))
        extra_revisions = []

        def call(*args):
            if args[0] == "account":
                return dict(id=SUB)
            if args[0] == "identity":
                if "hhc-ai-api-caller-webui" in args:
                    return dict(id=CALLER, **CALLER_IDS)
                if "hhc-ai-api-webui-mcp" in args:
                    return dict(id=MCP_ROLE, **MCP_IDS)
                return dict(id=u.files.identity(SUB, "nas-files"), **base)
            url = args[args.index("--url")+1]
            app = self.apps["webui" if "hhc-webui" in url else "inference"]
            if "/revisions?" in url:
                return dict(value=[dict(name=app["properties"]["latestReadyRevisionName"], properties=dict(active=True)),
                                   *extra_revisions])
            if "/revisions/" in url:
                return dict(properties=dict(template=app["properties"]["template"], healthState="Healthy",
                                            active=True, trafficWeight=100))
            return deepcopy(app)

        def apply(url, body):
            if env["STAGE"] in u.mcp.VISION_API:
                self.assertIn("hhc-ai-api", url)
                self.assertEqual(set(body), {"properties"})
                self.assertEqual(set(body["properties"]), {"template"})
                rev = "hhc-ai-api--vision" + str(change.call_count)
                self.apps["inference"]["properties"].update(template=body["properties"]["template"],
                                                            latestRevisionName=rev, latestReadyRevisionName=rev)
                return
            self.assertIn("hhc-webui", url)
            self.assertEqual(set(body), {"properties"})
            expected = {"template"} if env["STAGE"] in (*u.mcp.INTEGRATED, *u.mcp.MEMORY_DEFAULT, *u.mcp.BRANDING, *u.mcp.FULL_WEB_SEARCH, *u.mcp.PERSONAL_FILES, *u.mcp.VISION_UI, *u.mcp.PYTHON_UI, *u.mcp.SUBAGENT_UI, u.mcp.AUTOMATION_UI[1]) else (
                {"configuration"} if env["STAGE"] in (*u.mcp.CONFIG_CLEANUPS, u.mcp.AUTOMATION_CLEANUP) else {"template", "configuration"})
            self.assertEqual(set(body["properties"]), expected)
            delta = body["properties"]
            web["configuration"].update(delta.get("configuration", {}))
            if "template" in delta:
                rev = "hhc-webui--integrated" + str(change.call_count)
                web.update(template=delta["template"], latestRevisionName=rev, latestReadyRevisionName=rev)

        def read(path):
            return SHA if path.name == "revision" else receipt

        with patch.object(u.nas, "PREFIX_HASH", service.sha(ro["prefix"])), patch.object(u, "az", call), \
             patch.object(Path, "read_text", read), patch.object(u.files, "patch", side_effect=apply) as change:
            def invoke():
                with patch.dict(os.environ, env), patch("sys.stdout", new_callable=io.StringIO) as out:
                    u.main()
                    return next(line.split()[-1] for line in out.getvalue().splitlines() if line.startswith("Review SHA256"))

            for stage in u.mcp.INTEGRATED:
                count = change.call_count
                env.update(STAGE=stage, REVIEWED="")
                for bad in ("", "6"*64, "latest"):
                    with patch.dict(env, NATIVE_BASE=bad), self.assertRaises(ValueError):
                        invoke()
                with patch.dict(env, DISPATCH_ACCOUNT_BASE="6"*64), self.assertRaises(ValueError):
                    invoke()
                env["REVIEWED"] = invoke()
                with patch.dict(env, REVIEWED="stale"), self.assertRaises(ValueError):
                    invoke()
                self.assertEqual(change.call_count, count)
                invoke()
                self.assertEqual(change.call_count, count+1)
                self.assertEqual(self.apps["inference"], before["inference"])
                self.assertEqual(self.apps["webui"]["identity"], before["webui"]["identity"])
                self.assertEqual(web["configuration"], before["webui"]["properties"]["configuration"])
                if stage == u.mcp.INTEGRATED[0]:
                    desired = json.dumps({"catalog": "1"*32, "canva-client-secret": "2"*32})
                    active_template = deepcopy(web["template"])
                    with patch.dict(env, MCP_CONFIG_DESIRED=desired):
                        for config_stage in u.mcp.CONFIG_STAGES:
                            env.update(STAGE=config_stage, REVIEWED="")
                            prior = change.call_count
                            with patch.dict(env, MCP_CONFIG_DESIRED=""), self.assertRaises(ValueError):
                                invoke()
                            env["REVIEWED"] = invoke()
                            if config_stage in u.mcp.CONFIG_CLEANUPS:
                                extra_revisions.append(dict(name="hhc-webui--old", properties=dict(active=True)))
                                with self.assertRaises(ValueError):
                                    invoke()
                                extra_revisions.clear()
                            self.assertEqual(change.call_count, prior)
                            invoke()
                            self.assertEqual(change.call_count, prior+1)
                            self.assertEqual(self.apps["inference"], before["inference"])
                        self.assertEqual(web["template"], active_template)
                        self.assertEqual(u.files.normalized_config(web["configuration"]),
                                         u.files.normalized_config(before["webui"]["properties"]["configuration"]))
                        web["configuration"]["secrets"] = deepcopy(before["webui"]["properties"]["configuration"]["secrets"])
                    old_receipt = receipt
                    receipt = receipt.replace("2"*64, "1"*64)
                    with patch.object(u.worker, "INTEGRATED_ACCOUNT_BASE", "2"*64):
                        for memory_stage in u.mcp.MEMORY_DEFAULT:
                            env.update(STAGE=memory_stage, REVIEWED="")
                            prior = change.call_count
                            with patch.dict(env, NATIVE_BASE=""), self.assertRaises(ValueError):
                                invoke()
                            with patch.dict(env, MCP_CONFIG_DESIRED=desired), self.assertRaises(ValueError):
                                invoke()
                            env["REVIEWED"] = invoke()
                            with patch.dict(env, REVIEWED="stale"), self.assertRaises(ValueError):
                                invoke()
                            self.assertEqual(change.call_count, prior)
                            invoke()
                            self.assertEqual(change.call_count, prior+1)
                            expected = deepcopy(active_template)
                            if memory_stage == u.mcp.MEMORY_DEFAULT[0]:
                                dest_account, dest_chat, _ = expected["containers"]
                                dest_account["image"] = u.ui.image("account", "1"*64)
                                u.files.index(dest_chat["env"])["DEFAULT_INTERFACE_SETTINGS"]["value"] = '{"memory":true}'
                            self.assertEqual(change.call_args.args[1], {"properties": {"template": expected}})
                            self.assertEqual(web["template"], expected)
                            self.assertEqual(self.apps["inference"], before["inference"])
                            self.assertEqual(self.apps["webui"]["identity"], before["webui"]["identity"])
                            self.assertEqual(web["configuration"], before["webui"]["properties"]["configuration"])
                            if memory_stage == u.mcp.MEMORY_DEFAULT[0]:
                                memory_receipt = receipt
                                receipt = receipt.replace("1"*64, "a"*64)
                                branding_base = deepcopy(web["template"])
                                with patch.object(u.worker, "MEMORY_ACCOUNT_BASE", "1"*64):
                                    for branding_stage in u.mcp.BRANDING:
                                        env.update(STAGE=branding_stage, REVIEWED="")
                                        prior = change.call_count
                                        with patch.dict(env, NATIVE_BASE=""), self.assertRaises(ValueError):
                                            invoke()
                                        with patch.dict(env, MCP_CONFIG_DESIRED=desired), self.assertRaises(ValueError):
                                            invoke()
                                        env["REVIEWED"] = invoke()
                                        with patch.dict(env, REVIEWED="stale"), self.assertRaises(ValueError):
                                            invoke()
                                        self.assertEqual(change.call_count, prior)
                                        invoke()
                                        self.assertEqual(change.call_count, prior+1)
                                        branded = deepcopy(branding_base)
                                        if branding_stage == u.mcp.BRANDING[0]:
                                            u.files.index(branded["containers"])["account"]["image"] = u.ui.image("account", "a"*64)
                                        self.assertEqual(change.call_args.args[1], {"properties": {"template": branded}})
                                        self.assertEqual(web["template"], branded)
                                        self.assertEqual(self.apps["inference"], before["inference"])
                                        self.assertEqual(self.apps["webui"]["identity"], before["webui"]["identity"])
                                        self.assertEqual(web["configuration"], before["webui"]["properties"]["configuration"])
                                        if branding_stage == u.mcp.BRANDING[0]:
                                            full_receipt = "\n".join(u.ui.image(k, v*64) for k, v in zip(("account", "chat", "document-worker"), "0fd"))
                                            def read_full(path):
                                                return SHA if path.name == "revision" else full_receipt

                                            with patch.object(Path, "read_text", read_full), \
                                                 patch.object(u.worker, "FULL_ACCOUNT_BASE", "0"*64), \
                                                 patch.object(u.worker, "BRANDING_ACCOUNT_BASE", "a"*64):
                                                full_base = deepcopy(web["template"])
                                                for full_stage in u.mcp.FULL_WEB_SEARCH:
                                                    env.update(STAGE=full_stage, REVIEWED="")
                                                    prior = change.call_count
                                                    for invalid in ({"NATIVE_BASE": ""}, {"WEBUI_RUNTIME_BASE": "f"*64},
                                                                    {"MCP_CONFIG_DESIRED": desired}):
                                                        with patch.dict(env, invalid), self.assertRaises(ValueError):
                                                            invoke()
                                                    env["REVIEWED"] = invoke()
                                                    with patch.dict(env, REVIEWED="stale"), self.assertRaises(ValueError):
                                                        invoke()
                                                    self.assertEqual(change.call_count, prior)
                                                    invoke()
                                                    self.assertEqual(change.call_count, prior+1)
                                                    self.assertEqual(self.apps["inference"], before["inference"])
                                                    self.assertEqual(self.apps["webui"]["identity"], before["webui"]["identity"])
                                                    self.assertEqual(web["configuration"], before["webui"]["properties"]["configuration"])
                                                    if full_stage == u.mcp.FULL_WEB_SEARCH[0]:
                                                        full_account, full_chat, full_document = web["template"]["containers"]
                                                        self.assertEqual(full_account["image"], u.ui.image("account", "0"*64))
                                                        self.assertEqual(full_chat["image"], u.ui.image("chat", "f"*64))
                                                        self.assertEqual(full_document, full_base["containers"][2])
                                                        with patch.dict(env, STAGE=u.mcp.CONFIG, REVIEWED="", MCP_CONFIG_DESIRED=desired):
                                                            with self.assertRaises(ValueError):
                                                                invoke()
                                                            with patch.dict(env, WEBUI_RUNTIME_BASE="f"*64):
                                                                self.assertTrue(invoke())
                                                            self.assertEqual(change.call_count, prior+1)
                                                        self.files_main_roundtrip(env, invoke, change, desired)
                                                self.assertEqual(web["template"], full_base)
                                receipt = memory_receipt
                    receipt = old_receipt
            self.assertEqual(web["template"], before["webui"]["properties"]["template"])


if __name__ == "__main__":
    unittest.main()
