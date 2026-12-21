import unittest
import json
from pathlib import Path
from tempfile import TemporaryDirectory

import budget_preview as budget
from copy import deepcopy

import bootstrap as b

SUB = "test-subscription"
BUILDS = {key: str(i) * 64 for i, key in enumerate(("api", "webui", "documents"))}
PINS = {key: "a" * 32 for key in b.PINS}


def plan(stage):
    manual = stage == "migrate"
    return {
        "status": "Succeeded",
        "changes": [
            {
                "changeType": "Create",
                "resourceId": b.resource_id(SUB, stage),
                "after": {
                    "properties": {
                        (
                            "environmentId" if manual else "managedEnvironmentId"
                        ): f"/subscriptions/{SUB}/resourceGroups/alive/providers/Microsoft.App/managedEnvironments/alive-env",
                        "workloadProfileName": "Consumption",
                        "template": {"containers": [{"name": stage, "env": []}]},
                        "configuration": (
                            {"triggerType": "Manual"}
                            if manual
                            else {
                                "ingress": {
                                    "external": False,
                                    "allowInsecure": False,
                                    "targetPort": (
                                        8080 if stage == "inference" else 8081
                                    ),
                                }
                            }
                        ),
                    }
                },
            }
        ],
    }


class Bootstrap(unittest.TestCase):
    def test_receipt(self):
        lines = [f"alive.azurecr.io/hhc-ai-{k}@sha256:{v}" for k, v in BUILDS.items()]
        self.assertEqual(b.images(lines), BUILDS)
        for altered in (
            lines[:2],
            lines * 2,
            lines + ["unreviewed"],
            [lines[0].replace("alive.", "evil."), *lines[1:]],
        ):
            with self.assertRaises(ValueError):
                b.images(altered)

    def test_parameters(self):
        self.assertEqual(
            b.parameters("migrate", PINS, {"ignored": True}, BUILDS)["routes"]["value"],
            {},
        )
        for pins, routes in [
            (PINS, {}),
            ({**PINS, "migrate": "latest"}, {"webui": {}}),
            ({**PINS, "extra": "b" * 32}, {"webui": {}}),
        ]:
            with self.assertRaises(ValueError):
                b.parameters("inference", pins, routes, BUILDS)
        ui = b.parameters(
            "webui",
            {k: "a" * 32 for k in ("database", "session", "oidc", "chat", "document")},
            {},
            BUILDS,
        )
        self.assertEqual(ui["admission"]["value"], "bootstrap")
        self.assertEqual(ui["documents"]["value"]["workerDigest"], BUILDS["documents"])

    def test_only_exact_migration_execution(self):
        execution = "hhc-ai-api-migrate-abc"
        role = f"/subscriptions/{SUB}/resourceGroups/hhc-ai-api/providers/Microsoft.ManagedIdentity/userAssignedIdentities/hhc-ai-api-migrate"
        template = {
            "containers": [
                {
                    "name": "migrate",
                    "image": "alive.azurecr.io/hhc-ai-api@sha256:" + BUILDS["api"],
                    "args": ["migrate"],
                    "env": [{"name": "AI_DATABASE_URL", "secretRef": "database"}],
                }
            ]
        }
        job = {
            "identity": {"type": "UserAssigned", "userAssignedIdentities": {role: {}}},
            "properties": {
                "template": template,
                "configuration": {
                    "triggerType": "Manual",
                    "replicaRetryLimit": 0,
                    "secrets": [
                        {
                            "name": "database",
                            "identity": role,
                            "keyVaultUrl": "https://alive-vault.vault.azure.net/secrets/hhc-ai-api-migrate-database-url/"
                            + PINS["migrate"],
                        }
                    ],
                },
            },
        }
        runs = [
            {
                "name": execution,
                "properties": {
                    "status": "Succeeded",
                    "endTime": "now",
                    "template": deepcopy(template),
                },
            }
        ]

        def check(j, r):
            b.verify_migration(SUB, j, r, execution, BUILDS["api"], PINS["migrate"])

        check(job, runs)
        augmented = deepcopy(runs)
        env = augmented[0]["properties"]["template"]["containers"][0]["env"]
        env.extend({"name": k, "value": v} for k, v in b.telemetry().items())
        self.assertEqual(len(env), 8)
        check(job, augmented)
        for invalid in (
            env[:-1],
            env + [env[1]],
            env[:1] + [dict(env[1], value="invalid")] + env[2:],
        ):
            with self.assertRaises(ValueError):
                bad = deepcopy(augmented)
                bad[0]["properties"]["template"]["containers"][0]["env"] = invalid
                check(job, bad)
        with self.assertRaises(ValueError):
            j = deepcopy(job)
            j["properties"]["template"]["containers"][0]["env"] = env
            check(j, augmented)
        for change in (
            {"args": ["report"]},
            {"image": "other@sha256:" + BUILDS["api"]},
            {"command": ["other"]},
            {"env": [{"name": "AI_DATABASE_URL", "secretRef": "other"}]},
        ):
            for target in (0, 1):
                j, r = deepcopy((job, runs))
                (j, r[0])[target]["properties"]["template"]["containers"][0].update(
                    change
                )
                with self.assertRaises(ValueError):
                    check(j, r)
        for bad in ([], runs * 2, [dict(runs[0], name=execution + "x")]):
            with self.assertRaises(ValueError):
                check(job, bad)
        for changes in ({"identity": "other"}, {"keyVaultUrl": "different version"}):
            j = deepcopy(job)
            j["properties"]["configuration"]["secrets"][0].update(changes)
            with self.assertRaises(ValueError):
                check(j, runs)

    def test_optional_budget(self):
        routes = {"webui": {}}
        stage = "inference"
        raw = '{"total":2,"workloads":{"webui":{"cap":1}}}'
        default = b.parameters(stage, PINS, routes, BUILDS)
        self.assertNotIn("budgetJson", default)
        for other in ["migrate", "webui"]:
            with self.assertRaises(ValueError):
                b.parameters(other, PINS, routes, BUILDS, raw)
        args = b.parameters(stage, PINS, routes, BUILDS, raw)
        p = plan(stage)
        env = p["changes"][0]["after"]["properties"]["template"]["containers"][0]["env"]
        entry = {"name": "AI_BUDGET_JSON", "value": raw}
        env.append(entry)
        digest = b.preview(stage, SUB, p, {}, args, "abc")
        with self.assertRaises(ValueError):
            b.preview(stage, SUB, p, {}, default, "abc")
        for invalid in ([], [entry, entry], [dict(entry, value="{}")], [dict(entry, secretRef="other")]):
            env[:] = invalid
            with self.assertRaises(ValueError):
                b.preview(stage, SUB, p, {}, args, "abc")
        env.clear()
        self.assertNotEqual(digest, b.preview(stage, SUB, p, {}, default, "abc"))

    def test_existing_budget_preview(self):
        current = plan("inference")["changes"][0]["after"]
        current.update(id=b.resource_id(SUB, "inference"), name=b.GROUP)
        props = current["properties"]
        props.update(latestRevisionName="a", latestReadyRevisionName="a")
        props["configuration"]["activeRevisionsMode"] = "Single"
        props["configuration"]["ingress"]["traffic"] = [{"latestRevision": True, "weight": 100}]
        (container,) = props["template"]["containers"]
        container["image"] = "alive.azurecr.io/hhc-ai-api@sha256:" + "f"*64
        container["env"] = [
            {"name": "AI_OPENAI_MONTHLY_MICROS", "value": "2"},
            {"name": "AI_AZURE_MONTHLY_MICROS", "value": "1"},
            {"name": "AI_ROUTES_JSON", "value": "fixture"},
        ]
        with TemporaryDirectory() as temp:
            path = Path(temp)
            template = {"variables": {"openAIAllowance": 2, "azureAllowance": 1},
                        "parameters": {"budgetJson": {"defaultValue": ""}}}
            (path / "main.json").write_text(json.dumps(template))
            (path / "revision").write_text("b" * 40)
            lines = [f"alive.azurecr.io/hhc-ai-{k}@sha256:{v}" for k, v in BUILDS.items()]
            (path / "images").write_text("\n".join(lines))

            def preview(policy):
                def validate(template, routes, raw):
                    self.assertEqual(routes, "fixture")
                    b.require(raw in ("old", "new"))
                return budget.review(current, path, policy, SUB, "b"*40, validate)

            (path / "revision").write_text("c" * 40)
            with self.assertRaises(ValueError):
                preview("new")
            (path / "revision").write_text("b" * 40)
            self.assertEqual(preview("new")["next"], "image-only")
            container["image"] = lines[0]
            draft = preview("new")
            self.assertEqual(draft["next"], "drain-before-policy")
            self.assertNotEqual(draft["review"], preview("old")["review"])
            container["env"].append({"name": "AI_BUDGET_JSON", "value": "new"})
            self.assertEqual(preview("new")["next"], "unchanged")
            for bad in ("", "bad"):
                with self.assertRaises(ValueError):
                    preview(bad)
            container["env"].append(container["env"][-1])
            with self.assertRaises(ValueError):
                preview("new")
            container["env"].pop()
            container["env"][0]["value"] = "3"
            with self.assertRaises(ValueError):
                preview("new")
            container["env"][0]["value"] = "2"
            props["latestRevisionName"] = "pending"
            with self.assertRaises(ValueError):
                preview("new")

    def test_preview(self):
        for stage in b.NAMES:
            expected = plan(stage)

            def check(p):
                return b.preview(stage, SUB, p, {}, {}, "abc")

            digest = check(expected)
            self.assertEqual(len(digest), 64)
            self.assertNotEqual(
                digest, b.preview(stage, SUB, expected, {}, {"new": True}, "abc")
            )
            for mutate in [
                lambda p: p.update(status="Failed"),
                lambda p: p["changes"].append({"changeType": "Modify"}),
                lambda p: p["changes"][0].update(
                    resourceId=b.resource_id("other", stage)
                ),
                lambda p: p["changes"][0].update(changeType="Delete"),
                lambda p: p["changes"][0].update(changeType="Modify"),
                lambda p: p["changes"][0]["after"]["properties"].update(
                    configuration={
                        "ingress": {"external": True},
                        "triggerType": "Manual",
                    }
                ),
            ]:
                bad = deepcopy(expected)
                mutate(bad)
                with self.assertRaises((ValueError, KeyError)):
                    check(bad)


if __name__ == "__main__":
    unittest.main()
