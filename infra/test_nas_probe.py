import copy
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch
import nas_probe

from nas_probe import FILES, NAME, job_id, parameters, preview, verify_template

arm = json.loads(Path(sys.argv.pop()).read_text())
pins = {key: str(i) * 32 for i, key in enumerate(FILES)}
args = parameters("10.1.2.3", pins, "a" * 64)


def fixture():
    (job,) = copy.deepcopy(arm["resources"])
    assert job["type"] == "Microsoft.App/jobs" and job["name"] == NAME
    assert {b["name"]: b["path"] for b in arm["variables"]["bindings"]} == FILES
    identity = job_id("test").split("/providers/")[0] + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities/" + NAME
    job["identity"]["userAssignedIdentities"] = {identity: {}}
    props = job["properties"]
    props["environmentId"] = "/subscriptions/test/resourceGroups/alive/providers/Microsoft.App/managedEnvironments/alive-env"
    cfg = props["configuration"]
    cfg["identitySettings"][0]["identity"] = cfg["registries"][0]["identity"] = identity
    cfg["secrets"] = [dict(name=k, identity=identity,
                           keyVaultUrl=f"https://alive-vault.vault.azure.net/secrets/hhc-webui-nas-{k}/{v}")
                      for k, v in pins.items()]
    template = props["template"]
    template["volumes"][0]["secrets"] = [dict(secretRef=k, path=v) for k, v in FILES.items()]
    c = template["containers"][0]
    c["env"][0]["value"] = "10.1.2.3"
    c["image"] = "alive.azurecr.io/hhc-ai-api@sha256:" + "a" * 64
    return dict(status="Succeeded", changes=[dict(resourceId=job_id("test"), changeType="Create", after=job)])


class Probe(unittest.TestCase):
    def test_review(self):
        plan = fixture()
        digest = preview(plan, "test", args, "first", arm)
        self.assertNotEqual(digest, preview(plan, "test", args, "next", arm))
        for change in ("Modify", "Delete", "Deploy"):
            plan["changes"][0]["changeType"] = change
            with self.assertRaises(ValueError):
                preview(plan, "test", args, "first", arm)

    def test_masked_plan_only(self):
        plan = fixture()
        job = plan["changes"][0]["after"]
        props = job["properties"]
        secrets = props["configuration"]["secrets"]
        for item in secrets:
            item["name"] = "*******"
        paths = props["template"]["volumes"][0]["secrets"]
        for item in paths:
            item.update(path="*******", secretRef="*******")
        preview(plan, "test", args, "first", arm)
        with self.assertRaises(ValueError):
            nas_probe.verify_job(job, "test", args)
        with self.assertRaises(ValueError):
            preview(plan, "test", args, "first", dict(arm, modified=True))
        paths[0]["path"] = "other"
        with self.assertRaises(ValueError):
            preview(plan, "test", args, "first", arm)
        paths[0]["path"] = "*******"
        secrets[0]["keyVaultUrl"] += "other"
        with self.assertRaises(ValueError):
            preview(plan, "test", args, "first", arm)

    def test_drift(self):
        for mutate in (
            lambda cfg, t: cfg.update(triggerType="Schedule"),
            lambda cfg, t: cfg["identitySettings"][0].update(lifecycle="All"),
            lambda cfg, t: cfg["secrets"][0].update(keyVaultUrl="other"),
            lambda cfg, t: t.update(initContainers=[{}]),
            lambda cfg, t: t["containers"].append({}),
            lambda cfg, t: t["containers"][0].update(command=["sh"]),
            lambda cfg, t: t["containers"][0].update(image="other"),
            lambda cfg, t: t["containers"][0]["env"].append(dict(name="PROXY", value="other")),
            lambda cfg, t: t["volumes"][0]["secrets"][0].update(path="other"),
        ):
            plan = fixture()
            props = plan["changes"][0]["after"]["properties"]
            mutate(props["configuration"], props["template"])
            with self.assertRaises(ValueError):
                preview(plan, "test", args, "first", arm)

    def test_execution(self):
        template = fixture()["changes"][0]["after"]["properties"]["template"]
        verify_template(template, args, True)
        del template["volumes"], template["containers"][0]["volumeMounts"]
        verify_template(template, args, True)
        with self.assertRaises(KeyError):
            verify_template(template, args)
        template["containers"][0]["args"] = ["migrate"]
        with self.assertRaises(ValueError):
            verify_template(template, args, True)

    def test_empty_start_response_and_late_drift(self):
        plan = fixture()
        job = plan["changes"][0]["after"]
        run = dict(name=NAME + "-test", properties=dict(status="Succeeded", endTime="done",
                   template=job["properties"]["template"]))
        drift = copy.deepcopy(job)
        drift["properties"]["configuration"]["identitySettings"][0]["lifecycle"] = "All"
        builds = "\n".join(f"alive.azurecr.io/hhc-ai-{name}@sha256:{letter * 64}"
                           for name, letter in zip(("api", "documents", "webui"), "abc"))
        env = dict(SUBSCRIPTION="test", GITHUB_SHA="first", RELAY="10.1.2.3", NAS_PINS=json.dumps(pins),
                   REVIEWED=preview(plan, "test", args, "first", arm))
        replies = [dict(id="test"), plan, dict(properties=dict(provisioningState="Succeeded")),
                   job, dict(value=[]), dict(value=[run]), drift]
        with patch.dict(nas_probe.os.environ, env), patch.object(Path, "read_text", side_effect=[
                "first", builds, json.dumps(arm)]), patch.object(nas_probe, "az", side_effect=replies),                 patch.object(nas_probe.subprocess, "run", return_value=None) as start:
            with self.assertRaises(ValueError):
                nas_probe.main()
            start.assert_called_once()
            self.assertIn("/start?", " ".join(start.call_args.args[0]))

    def test_parameters(self):
        for ip, versions in [("127.0.0.1", pins), ("169.254.169.254", pins), ("8.8.8.8", pins),
                             ("10.0.0.1", {}), ("10.0.0.1", dict(pins, extra="a" * 32))]:
            with self.assertRaises(ValueError):
                parameters(ip, versions, "a" * 64)


if __name__ == "__main__":
    unittest.main()
