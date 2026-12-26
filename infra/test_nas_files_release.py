from copy import deepcopy
import json
import os
from pathlib import Path
import unittest
from unittest.mock import patch

import nas_files_release as n
import test_webui_account


class Release(unittest.TestCase):
    def setUp(self):
        f = test_webui_account.TestAdmissionRelease()
        f.setUp()
        self.app = f.app
        self.target = f.target
        self.sub = "fixture"
        self.sha = "a"*40
        self.b = {
            "principalId": "11111111-1111-4111-8111-111111111111",
            "clientId": "22222222-2222-4222-8222-222222222222",
            "relay": "10.0.0.1", "root": "/synthetic", "accountDigest": f.target,
            "versions": {k: v*32 for k, v in zip(n.FILES, "abc")},
        }
        role = n.identity(self.sub, "caller-webui")
        self.app["identity"] = {"type": "UserAssigned", "userAssignedIdentities": {role: {}}}
        cfg = self.app["properties"]["configuration"]
        cfg.update(registries=[dict(server="alive.azurecr.io", identity=role)],
                   secrets=[dict(name=k, identity=role, keyVaultUrl=n.VAULT+v+"/"+"f"*32)
                            for k, v in n.BASE_KEYS.items()])
        self.app["properties"]["template"]["containers"][0]["env"] = [dict(name="WEBUI_ADMISSION", value="bootstrap")]

    def plan(self, src=None, stage=n.DEPLOY):
        return n.preview(src or self.app, self.sub, stage, self.sha, self.target, self.b)

    def test_binding(self):
        self.assertEqual(n.binding(json.dumps(self.b)), self.b)
        for change in [{"root": s} for s in ("", "/", "/a//b", "/..", "/a/../b", "/%2e", "/x\n")] + [
            {"relay": "169.254.169.254"}, {"relay": "1.1.1.1"}, {"relay": "host.invalid"},
            {"versions": {}}, {"versions": dict(self.b["versions"], other="a"*32)},
            {"principalId": "wrong"}, {"accountDigest": n.BASE},
        ]:
            with self.assertRaises(ValueError):
                n.binding(json.dumps(dict(self.b, **change)))

    def test_exact_scope_and_two_step_rollback(self):
        original = deepcopy(self.app)
        digest, body, live = self.plan()
        self.assertEqual(original, self.app)
        self.assertEqual(set(body["properties"]), {"template", "configuration"})
        self.assertEqual(set(body["properties"]["configuration"]), {"secrets", "identitySettings"})
        t = live["properties"]["template"]
        self.assertEqual(t["containers"][1:], original["properties"]["template"]["containers"][1:])
        self.assertEqual(t["containers"][0]["volumeMounts"], [n.MOUNT])
        self.assertEqual(len(t["volumes"][0]["secrets"]), 3)
        config = live["properties"]["configuration"]
        self.assertEqual(config["identitySettings"][0]["lifecycle"], "None")
        before = deepcopy(live)
        t["volumes"][0]["secrets"].reverse()
        config["secrets"].reverse()
        for item in config["secrets"] + config["identitySettings"]:
            item["identity"] = item["identity"].upper()
        ids = live["identity"]["userAssignedIdentities"]
        live["identity"]["userAssignedIdentities"] = {k.upper(): v for k,v in ids.items()}
        self.assertEqual(n.normalized_identity(live["identity"]),n.normalized_identity(before["identity"]))
        self.assertEqual(n.normalized_config(config),n.normalized_config(before["properties"]["configuration"]))
        self.assertEqual(n.normalize(t),n.normalize(before["properties"]["template"]))
        back, undo, rolled = self.plan(live, n.ROLLBACK)
        self.assertNotEqual(back, digest)
        self.assertEqual(set(undo), {"properties"})
        self.assertEqual(set(undo["properties"]), {"template"})
        self.assertEqual(n.normalize(undo["properties"]["template"]),original["properties"]["template"])
        _, cleanup, final = self.plan(rolled, n.CLEANUP)
        self.assertNotIn("template", cleanup["properties"])
        self.assertEqual(n.normalized_identity(final["identity"]),n.normalized_identity(original["identity"]))
        self.assertEqual(n.normalized_config(final["properties"]["configuration"]),
                         n.normalized_config(original["properties"]["configuration"]))

    def test_drift(self):
        digest, _, live = self.plan()
        for path,value in [
            (("configuration","identitySettings",0,"lifecycle"),"All"),
            (("configuration","secrets",-1,"keyVaultUrl"),n.VAULT+"probe/"+"a"*32),
            (("configuration","secrets",-1,"identity"),n.identity(self.sub,"nas-probe")),
            (("template","containers",1,"volumeMounts"),[n.MOUNT]),
            (("template","containers",2,"image"),"wrong"),
            (("template","containers",0,"env",0,"value"),"false"),
            (("template","volumes",0,"secrets",0,"secretRef"),"chat"),
            (("latestRevisionName",),"pending"),
        ]:
            app=deepcopy(live)
            obj=app["properties"]
            for k in path[:-1]:
                obj=obj[k]
            obj[path[-1]]=value
            with self.assertRaises(ValueError):
                self.plan(app,n.ROLLBACK)
        with self.assertRaises(ValueError):
            self.plan(live,n.CLEANUP)
        self.b["root"]="/changed"
        self.assertNotEqual(self.plan()[0],digest)
        self.b["accountDigest"]="b"*64
        with self.assertRaises(ValueError):
            self.plan()

    def test_preview_apply_and_drift(self):
        digest, _, live = self.plan()
        live["properties"].update(latestRevisionName="hhc-webui--next",latestReadyRevisionName="hhc-webui--next")
        current=deepcopy(self.app)
        env=dict(SUBSCRIPTION=self.sub,GITHUB_SHA=self.sha,STAGE=n.DEPLOY,
                 NAS_BINDING=json.dumps(self.b),REVIEWED="")
        def read(path):
            if path.name=="revision":
                return self.sha
            return "\n".join(f"alive.azurecr.io/hhc-ai-{k}@sha256:{v*64}"
                             for k,v in zip(["api","webui","documents"],"abc"))
        def az(*args):
            if args[0]=="account":
                return {"id":self.sub}
            if args[0]=="identity":
                return dict(id=n.identity(self.sub,"nas-files"),**self.b)
            if "/revisions/" in args[-1]:
                return {"properties":dict(healthState="Healthy",active=True,trafficWeight=100,
                                          template=current["properties"]["template"])}
            return deepcopy(current)
        with patch.dict(os.environ,env),patch.object(Path,"read_text",read),patch.object(n,"az",az),patch.object(n,"patch") as write:
            n.main()
            write.assert_not_called()
            os.environ.update(env,REVIEWED=digest)
            current["properties"]["configuration"]["changed"]=True
            with self.assertRaises(ValueError):
                n.main()
            write.assert_not_called()
            current=deepcopy(self.app)
            os.environ.update(env,REVIEWED=digest)
            write.side_effect=lambda url,body:current.update(live)
            n.main()
            write.assert_called_once()


if __name__=="__main__":
    unittest.main()
