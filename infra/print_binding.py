"""Protected account-only print mount. Rollback keeps app refs until cleanup."""
import ipaddress
import re

from bootstrap import require
import mcp_release as mcp
import nas_files_release as files

ENABLE = "native-official-print-delivery"
ROLLBACK, CLEANUP = ENABLE + "-rollback", ENABLE + "-cleanup"
STATES = {ENABLE: ("off", "mounted"), ROLLBACK: ("mounted", "detached"), CLEANUP: ("detached", "off")}
ROLE = "webui-print"


class Binding(mcp.AccountMount):
    mount = dict(volumeName="print-relay", mountPath="/run/secrets/print-relay")
    reserved = ("print-relay", "hhc-print-relay-", "print_relay_ip", "print_c_profile")

    def __init__(self, stage, sub, account, raw):
        pins = mcp.pin_json(raw)
        require(pins.keys() == {*mcp.IDS, "versions", "relay", "profile"})
        self.ids = {k: pins[k] for k in mcp.IDS}
        require(len(set(self.ids.values())) == 2 and all(
            re.fullmatch("[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}", v) for v in self.ids.values()))
        versions = pins["versions"]
        require(versions.keys() == files.FILES.keys() and len(set(versions.values())) == 3
                and all(re.fullmatch("[0-9a-f]{32}", v) for v in versions.values()))
        ip = ipaddress.IPv4Address(pins["relay"])
        require(str(ip) == pins["relay"] and any(ip in ipaddress.ip_network(c)
                for c in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))
        require(re.fullmatch("[0-9a-f]{64}", pins["profile"]))
        self.source, self.destination = STATES.get(stage, ("mounted", "mounted"))
        self.after = account
        self.role = files.identity(sub, ROLE)
        self.env = [dict(name="PRINT_RELAY_IP", value=str(ip)), dict(name="PRINT_C_PROFILE", value=pins["profile"])]
        self.refs = [dict(name="print-relay-"+k, identity=self.role,
                          keyVaultUrl="https://hhc-ai-nas-kv.vault.azure.net/secrets/hhc-print-relay-"+k+"/"+versions[k]) for k in files.FILES]
        self.volume = dict(name="print-relay", storageType="Secret", secrets=sorted([
            dict(secretRef="print-relay-"+k, path=v) for k, v in files.FILES.items()], key=lambda s: s["secretRef"]))
