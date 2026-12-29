"""Review the producer with existing read access. No secret values or data API."""
import os
import re

from bootstrap import az, require
from worker_release import ADMISSION_ENV, ADMISSION_ORIGIN, ADMISSION_VAULT


def check(app, subscription, version):
    require(re.fullmatch("[0-9a-f]{32}", version))
    root = f"/subscriptions/{subscription}/resourceGroups/alive/providers/".lower()
    require(app["id"].lower() == root + "microsoft.app/containerapps/account-api")
    require(app["revision"] and app["revision"] == app["ready"] and app["mode"] == "Single")
    require(app["running"] == "Running" and app["provisioning"] == "Succeeded")
    require(app["external"] is False and app["insecure"] is False and app["port"] == 8081)
    require("https://" + app["host"] == ADMISSION_ORIGIN)
    require(app["refs"] == [ADMISSION_ENV["secretRef"]])
    require(app["urls"] == [ADMISSION_VAULT + version] and len(app["identities"]) == 1)
    require(app["identities"][0].lower() == root + "microsoft.managedidentity/userassignedidentities/account-api-identity")


def main():
    subscription, version = os.environ["SUBSCRIPTION"], os.environ["ACCOUNT_WEBUI_PRIVATE_SECRET_VERSION"]
    metadata = az("containerapp", "show", "--subscription", subscription, "-g", "alive", "-n", "account-api",
                  "--query", """{id:id,revision:properties.latestRevisionName,
ready:properties.latestReadyRevisionName,mode:properties.configuration.activeRevisionsMode,
running:properties.runningStatus,provisioning:properties.provisioningState,
host:properties.configuration.ingress.fqdn,external:properties.configuration.ingress.external,
insecure:properties.configuration.ingress.allowInsecure,port:properties.configuration.ingress.targetPort,
refs:properties.template.containers[0].env[?name=='ACCOUNT_WEBUI_PRIVATE_TOKEN'].secretRef,
urls:properties.configuration.secrets[?name=='account-webui-private-token'].keyVaultUrl,
identities:properties.configuration.secrets[?name=='account-webui-private-token'].identity}""")
    check(metadata, subscription, version)
    print("Account private HTTPS and fixed admission version verified", metadata["revision"], version)


if __name__ == "__main__":
    try:
        main()
    except Exception:
        raise SystemExit("Account admission metadata not verified. Stop before WebUI activation.") from None
