import unittest
from copy import deepcopy
from unittest.mock import patch
import os
import json

import webui_account as w


class TestAdmissionRelease(unittest.TestCase):
    def setUp(self):
        self.rid = w.resource_id("fixture", "webui")
        self.rev = "hhc-webui--fixture"
        self.target = "a" * 64
        self.p = {
            "configuration": {
                "activeRevisionsMode": "Single",
                "ingress": {
                    "external": False,
                    "allowInsecure": False,
                    "targetPort": 8081,
                    "traffic": [{"latestRevision": True, "weight": 100}],
                },
            },
            "template": {
                "scale": {"minReplicas": 1, "maxReplicas": 1},
                "containers": [
                    {"name": k, "image": w.image(k, v), "args": ["webui-auth"]}
                    for k, v in w.BASELINE.items()
                ],
            },
            "latestReadyRevisionName": self.rev,
            "latestRevisionName": self.rev,
            "provisioningState": "Succeeded",
            "runningStatus": "Running",
        }
        self.p["template"]["containers"][1]["env"] = [
            {"name": "ENABLE_PERSISTENT_CONFIG", "value": "false"}
        ]
        self.app = {"id": self.rid, "properties": self.p, "identity": {}}

    def plan(self, stage="webui-account", commit="main"):
        return w.preview(self.app, self.rid, stage, commit, self.target)

    def test_unhealthy_revision_can_only_be_rollback_source(self):
        p = {
            "healthState": "Unhealthy",
            "trafficWeight": 100,
            "active": True,
            "template": {
                "containers": [
                    {"name": "inference", "image": w.image("inference", self.target)}
                ]
            },
        }
        w.serving({"properties": p}, self.target, True, True)
        with self.assertRaises(ValueError):
            w.serving({"properties": p}, self.target, True)
        for key, value in (
            ("active", False),
            ("healthState", "None"),
            ("trafficWeight", 0),
        ):
            with patch.dict(p, {key: value}), self.assertRaises(ValueError):
                w.serving({"properties": p}, self.target, True, True)

    def test_inference_only_chat_changes_and_single_luna_rollback(self):
        rid = w.resource_id("fixture", "inference")
        self.app["id"] = rid
        rev = "hhc-ai-api--fixture"
        self.p.update(latestReadyRevisionName=rev, latestRevisionName=rev)
        self.p["configuration"]["ingress"]["targetPort"] = 8080
        self.p["template"]["scale"]["maxReplicas"] = 2
        tiers = json.loads(w.Path(w.__file__).with_name("chat_routes.json").read_text())
        other = {"line": {"fixture": True}}
        previous = dict(
            other,
            webui={
                "OpenAI": {"Model": "gpt-4.1-mini-2025-04-14"},
                "Azure": {"Model": "hhc-cms-translation-gpt41mini"},
            },
        )
        container = {
            "name": "inference",
            "image": w.image("inference", w.INFERENCE),
            "env": [
                {"name": "AI_ROUTES_JSON", "value": json.dumps(previous)},
                {"name": "fixture", "secretRef": "kept"},
            ],
        }
        self.p["template"]["containers"] = [container]

        def preview(stage="chat-models"):
            return w.preview(self.app, rid, stage, "main", self.target)[1][
                "properties"
            ]["template"]

        with patch.dict(os.environ, ROUTES=json.dumps(tiers)), self.assertRaises(
            ValueError
        ):
            preview()
        expected = dict(other, **tiers)
        with patch.dict(os.environ, ROUTES=json.dumps(expected)):
            candidate = preview()
            c = candidate["containers"][0]
            self.assertEqual(c["image"], w.image("inference", self.target))
            self.assertEqual(c["env"][1], container["env"][1])
            self.assertEqual(json.loads(c["env"][0]["value"]), expected)
            self.p["template"] = candidate
            with self.assertRaises(ValueError):
                preview()
            back = preview("chat-rollback")["containers"][0]
            self.assertEqual(back["image"], container["image"])
            self.assertEqual(
                json.loads(back["env"][0]["value"]), dict(other, webui=tiers["webui"])
            )

    def test_only_image_and_single_model_change_and_rollback_is_exact(self):
        start = deepcopy(self.app)
        digest, body, *_ = self.plan()
        self.assertEqual(self.app, start)
        self.p["template"]["containers"][0]["image"] = w.image("account", self.target)
        self.p["template"]["containers"][1]["env"].append(w.SINGLE.copy())
        self.assertEqual(body, {"properties": {"template": self.p["template"]}})
        other, undo, *_ = self.plan("webui-rollback")
        self.assertNotEqual(digest, other)
        self.assertEqual(
            undo, {"properties": {"template": start["properties"]["template"]}}
        )
        with self.assertRaises(ValueError):
            self.plan()

    def test_digest_binds_inputs_and_live_state(self):
        digest = self.plan()[0]
        self.assertNotEqual(digest, self.plan(commit="other")[0])
        self.p["template"]["containers"][2]["env"] = [{"name": "fixture"}]
        self.assertNotEqual(digest, self.plan()[0])
        self.app["identity"]["type"] = "fixture"
        self.assertNotEqual(digest, self.plan()[0])

    def test_drift_and_wrong_direction_rejected(self):
        for stage in ("webui", "webui-rollback"):
            with self.assertRaises(ValueError):
                self.plan(stage)
        for key, field, invalid in (
            (self.p, "latestRevisionName", "hhc-webui--pending"),
            (self.p["configuration"]["ingress"], "external", True),
            (self.p["configuration"]["ingress"], "traffic", []),
            (self.p["template"]["scale"], "maxReplicas", 2),
            (self.p["template"]["containers"][1], "image", "other"),
            (self.app, "id", "other"),
        ):
            with patch.dict(key, {field: invalid}), self.assertRaises(ValueError):
                self.plan()

    def test_no_write_before_exact_approval(self):
        for reviewed in ("", "mismatch", self.plan()[0]):
            writes = []

            def fake(*args):
                if args[0] == "account":
                    return {"id": "fixture"}
                if "/revisions/" in args[4]:
                    return {
                        "properties": {
                            "healthState": "Healthy",
                            "active": True,
                            "trafficWeight": 100,
                            "template": self.p["template"],
                        }
                    }
                return self.app

            def apply(args, **kwargs):
                writes.append(args)
                self.p["template"] = json.loads(args[args.index("--body") + 1])[
                    "properties"
                ]["template"]
                self.p.update(
                    latestRevisionName="hhc-webui--new",
                    latestReadyRevisionName="hhc-webui--new",
                )

            with patch.object(w.subprocess, "run", apply), patch.dict(
                os.environ,
                SUBSCRIPTION="fixture",
                STAGE="webui-account",
                GITHUB_SHA="main",
                REVIEWED=reviewed,
            ), patch.object(w.Path, "read_text", return_value="main"), patch.object(
                w, "images", return_value={"api": self.target}
            ), patch.object(
                w, "az", fake
            ):
                if reviewed == "mismatch":
                    with self.assertRaises(ValueError):
                        w.main()
                else:
                    w.main()
                self.assertEqual(len(writes), int(len(reviewed) == 64))

    def test_patch_timeout_rechecks_previous_traffic_without_retry(self):
        prior = {
            "properties": {
                "healthState": "Healthy",
                "trafficWeight": 100,
                "active": True,
                "template": self.p["template"],
            }
        }
        with patch.dict(
            os.environ,
            SUBSCRIPTION="fixture",
            STAGE="webui-account",
            GITHUB_SHA="main",
            REVIEWED=self.plan()[0],
        ), patch.object(w.Path, "read_text", return_value="main"), patch.object(
            w, "images", return_value={"api": self.target}
        ), patch.object(
            w, "az", side_effect=[{"id": "fixture"}, self.app, prior, self.app, prior]
        ) as reads, patch.object(
            w, "patch_template", side_effect=TimeoutError
        ) as write:
            with self.assertRaises(TimeoutError):
                w.main()
            write.assert_called_once()
            self.assertEqual(reads.call_count, 5)
            self.assertIn("/revisions/" + self.rev + "?", reads.call_args.args[4])

    def test_failed_candidate_stops_and_proves_previous_traffic(self):
        prior = {
            "properties": {
                "healthState": "Healthy",
                "trafficWeight": 100,
                "active": True,
                "template": deepcopy(self.p["template"]),
            }
        }
        self.p.update(
            latestRevisionName="hhc-webui--failed", provisioningState="Failed"
        )
        self.p["template"]["containers"][0]["image"] = w.image("account", self.target)
        with patch.dict(
            os.environ,
            SUBSCRIPTION="fixture",
            STAGE="webui-rollback",
            GITHUB_SHA="main",
            REVIEWED="invalid",
        ), patch.object(w.Path, "read_text", return_value="main"), patch.object(
            w, "images", return_value={"api": self.target}
        ), patch.object(
            w, "az", side_effect=[{"id": "fixture"}, self.app, prior]
        ), patch.object(
            w, "patch_template"
        ) as write:
            with self.assertRaisesRegex(ValueError, "unsuccessful candidate"):
                w.main()
            write.assert_not_called()
        prior["properties"]["trafficWeight"] = 50
        with self.assertRaises(ValueError):
            w.serving(prior, w.BASELINE["account"])


if __name__ == "__main__":
    unittest.main()
