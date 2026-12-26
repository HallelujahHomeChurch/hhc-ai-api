from copy import deepcopy
import hashlib
import io
import json
import os
from pathlib import Path
import unittest
from unittest.mock import patch

import nas_service_release as r
from compile_guide import build
import test_nas_files_release as f
import webui_account


def sha(data):
    return hashlib.sha256(data.encode()).hexdigest()


class Service(unittest.TestCase):
    def setUp(self):
        self.base = f.Release()
        self.base.setUp()
        self.target = "f" * 64
        self.personal = self.base.plan()[2]
        self.x = dict(prefix="https://test.invalid/secrets/ro/", version="b"*32,
                      roots=["/test" + str(i) for i in range(15)])
        self.subset = [v for i, v in enumerate(sorted(self.x['roots'])) if i not in (5, 13, 14)]
        self.guide = build(
            self.subset, [self.subset[0] + '/test-private週報'], 'general', 'reader')
        self.assertNotIn("test-private", self.guide)
        self.assertEqual(json.loads(self.guide)["hints"]["週報"], [0])
        for name, value in (("GUIDE_HASH", self.guide), ("SCOPE_HASH", "\n".join(self.subset)),
                            ("ROOT_HASH", "\n".join(sorted(self.x['roots'])))):
            patcher = patch.object(r, name, sha(value))
            patcher.start()
            self.addCleanup(patcher.stop)
        self.global_app = self.plan(self.personal, r.GLOBAL)[2]
        self.staff = self.plan(self.global_app, r.STAFF)[2]

    def plan(self, app, stage):
        x = dict(self.x, guide=self.guide) if stage in (r.ACCOUNT, r.ACCOUNT_ROLLBACK) else self.x
        return r.preview(app, self.base.sub, stage, self.base.sha, self.target, self.base.b,
                         x if stage in r.RO_STAGES else None)

    def test_scope_and_rollback(self):
        expected = deepcopy(self.personal)
        account = expected["properties"]["template"]["containers"][0]
        account["image"] = r.n.image("account", self.target)
        self.assertEqual(self.global_app, expected)
        r.n.index(account["env"])["WEBUI_ADMISSION"]["value"] = "staff"
        self.assertEqual(self.staff, expected)
        _, body, live = self.plan(self.staff, r.DEPLOY)
        self.assertEqual(list(body["properties"]["configuration"]), ["secrets"])
        t = live["properties"]["template"]
        self.assertEqual(t["containers"][1:], self.personal["properties"]["template"]["containers"][1:])
        self.assertEqual(t["containers"][0]["image"], account["image"])
        self.assertEqual(t["containers"][0]["volumeMounts"], [r.n.MOUNT, r.MOUNT])
        self.assertEqual(t["volumes"], [r.n.VOLUME, r.VOLUME])
        env = r.n.index(t["containers"][0]["env"])
        self.assertEqual(set(env), {"NAS_SERVICE_RO_ENABLED", "NAS_SERVICE_RO_ROOTS",
                                    "NAS_FILES_ENABLED", "NAS_FILES_RELAY_IP", "WEBUI_ADMISSION"})
        self.assertEqual(json.loads(env["NAS_SERVICE_RO_ROOTS"]["value"]), self.x["roots"])
        reordered = deepcopy(t)
        reordered["volumes"].reverse()
        reordered["containers"][0]["volumeMounts"].reverse()
        self.assertEqual(r.n.normalize(reordered), r.n.normalize(t))
        _, back, rolled = self.plan(live, r.ROLLBACK)
        self.assertEqual(list(back["properties"]), ["template"])
        _, clean, final = self.plan(rolled, r.CLEANUP)
        self.assertEqual(list(clean["properties"]), ["configuration"])
        self.assertEqual(final, self.staff)
        _, _, restricted = self.plan(final, "webui-staff-rollback")
        self.assertEqual(restricted, self.global_app)
        self.assertEqual(self.plan(restricted, "webui-global-rollback")[2], self.personal)

    def test_no_skipping_or_legacy_rollback(self):
        live = self.plan(self.staff, r.DEPLOY)[2]
        for app, stage in ((self.personal, r.STAFF), (self.personal, r.DEPLOY),
                           (self.global_app, r.DEPLOY), (self.staff, "webui-global-rollback"),
                           (live, "webui-staff-rollback"), (live, r.CLEANUP)):
            with self.assertRaises(ValueError):
                self.plan(app, stage)
        with self.assertRaises(ValueError):
            webui_account.preview(live, live["id"], "webui-rollback", self.base.sha, self.target)
        self.target = "e"*64
        with self.assertRaises(ValueError):
            self.plan(self.staff, r.DEPLOY)

    def test_ro_scope(self):
        self.target = r.RO_BASE
        staff = self.plan(self.plan(self.personal, r.GLOBAL)[2], r.STAFF)[2]
        live = self.plan(staff, r.DEPLOY)[2]
        with self.assertRaises(ValueError):
            self.plan(live, r.ACCOUNT)
        self.target = "f" * 64
        expected = deepcopy(live)
        template = expected["properties"]["template"]
        template["containers"][0]["image"] = r.n.image("account", self.target)
        env = template["containers"][0]["env"]
        r.n.index(env)["NAS_SERVICE_RO_ROOTS"]["value"] = json.dumps(self.subset, separators=(",", ":"))
        env.append(dict(name="NAS_SERVICE_RO_GUIDE", value=self.guide))
        with patch.object(r, "GUIDE_HASH", sha("different")), self.assertRaises(ValueError):
            self.plan(live, r.ACCOUNT)
        digest, body, upgraded = self.plan(live, r.ACCOUNT)
        self.assertEqual(upgraded, expected)
        self.assertEqual(body, {"properties": {"template": template}})
        back, undo, restored = self.plan(upgraded, r.ACCOUNT_ROLLBACK)
        self.assertNotEqual(back, digest)
        self.assertEqual(restored, live)
        self.assertEqual(undo, {"properties": {"template": live["properties"]["template"]}})
        for app, stage in ((staff, r.ACCOUNT), (upgraded, r.ACCOUNT), (live, r.ACCOUNT_ROLLBACK)):
            with self.assertRaises(ValueError):
                self.plan(app, stage)
        self.x["version"] = "9" * 32
        for app, stage in ((live, r.ACCOUNT), (upgraded, r.ACCOUNT_ROLLBACK)):
            with self.assertRaises(ValueError):
                self.plan(app, stage)

    def test_drift(self):
        _, _, live = self.plan(self.staff, r.DEPLOY)
        for mutate in (
            lambda p: p["configuration"]["secrets"][-1].update(keyVaultUrl="wrong"),
            lambda p: p["configuration"]["secrets"][-1].update(identity="wrong"),
            lambda p: p["configuration"]["identitySettings"][0].update(lifecycle="All"),
            lambda p: p["template"]["containers"][2].update(volumeMounts=[r.MOUNT]),
            lambda p: p["template"]["containers"][1]["env"].append(dict(name="BAD", secretRef="nas-ro-password")),
            lambda p: p["template"]["containers"][0]["env"].append(dict(name="NAS_SERVICE_RO_USERS", value="*")),
            lambda p: p["template"]["containers"][0]["env"].append(dict(name="WEBUI_ADMISSION", value="staff")),
            lambda p: p["template"]["volumes"][-1]["secrets"][0].update(path="other"),
        ):
            app = deepcopy(live)
            mutate(app["properties"])
            with self.assertRaises(ValueError):
                self.plan(app, r.ROLLBACK)

    def test_binding(self):
        with patch.object(r, "PREFIX_HASH", sha(self.x["prefix"])), patch.object(
            r, "ROOT_HASH", sha("\n".join(sorted(self.x["roots"])))
        ):
            self.assertEqual(r.binding(json.dumps(self.x)), self.x)
            for change in (dict(users=[]), dict(roots=["/home"] + self.x["roots"][1:]),
                           dict(prefix="https://test.invalid/secrets/rw/"), dict(version="latest"),
                           dict(password="unexpected")):
                with self.assertRaises(ValueError):
                    r.binding(json.dumps({**self.x, **change}))

    def test_protected_preview_apply_roundtrip(self):
        current = deepcopy(self.personal)
        env = dict(SUBSCRIPTION=self.base.sub, GITHUB_SHA=self.base.sha,
                   NAS_BINDING=json.dumps(self.base.b))

        def read(path):
            if path.name == "revision":
                return self.base.sha
            return "\n".join(f"alive.azurecr.io/hhc-ai-{k}@sha256:{v}"
                             for k, v in zip(["api", "webui", "documents"], [self.target, "b"*64, "c"*64]))

        def az(*args):
            if args[0] == "account":
                return {"id": self.base.sub}
            if args[0] == "identity":
                return dict(id=r.n.identity(self.base.sub, "nas-files"), **self.base.b)
            if "/revisions/" in args[-1]:
                return {"properties": dict(healthState="Healthy", active=True, trafficWeight=100,
                                           template=current["properties"]["template"])}
            return deepcopy(current)

        with patch.object(r, "PREFIX_HASH", sha(self.x["prefix"])), patch.object(
            r, "ROOT_HASH", sha("\n".join(sorted(self.x["roots"])))
        ), patch.object(Path, "read_text", read), patch.object(r.n, "az", az), patch.object(
            r.n, "patch"
        ) as write, patch.dict(os.environ), patch("sys.stdout", new_callable=io.StringIO) as log:
            for i, stage in enumerate((r.GLOBAL, r.STAFF, r.DEPLOY, r.ACCOUNT, r.ACCOUNT_ROLLBACK,
                                       r.ROLLBACK, r.CLEANUP,
                                       "webui-staff-rollback", "webui-global-rollback")):
                self.target = "f"*64 if stage in (r.ACCOUNT, r.ACCOUNT_ROLLBACK) else r.RO_BASE
                digest, body, expected = self.plan(current, stage)
                env.update(STAGE=stage, NAS_GUIDE=self.guide, NAS_RO_BINDING=json.dumps(self.x) if stage in r.RO_STAGES else "")
                os.environ.update(env, REVIEWED="")
                r.n.main()
                write.assert_not_called()
                os.environ.update(env, REVIEWED=digest)
                with patch.dict(current["properties"]["configuration"], drift=True), self.assertRaises(ValueError):
                    r.n.main()
                write.assert_not_called()
                if stage != r.CLEANUP:
                    rev = f"hhc-webui--next-{i}"
                    expected["properties"].update(latestRevisionName=rev, latestReadyRevisionName=rev)
                write.side_effect = lambda url, payload: current.update(expected)
                os.environ.update(env, REVIEWED=digest)
                r.n.main()
                write.assert_called_once()
                self.assertEqual(write.call_args[0][1], body)
                write.reset_mock()
            for private in (self.guide, self.x["prefix"], self.x["roots"][0], self.base.b["root"], self.base.b["relay"]):
                self.assertNotIn(private, log.getvalue())


if __name__ == "__main__":
    unittest.main()
