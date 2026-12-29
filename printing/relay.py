"""Native Linux C-only handoff. One process, one fixed destination, no spool files."""
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, HTTPServer
from ipaddress import IPv4Address, IPv4Network
from pathlib import Path
import os
import sys
import re
import socket
import sqlite3
import ssl
import subprocess
import time
import uuid
import http.client
import json

sys.path.insert(0, str(Path(__file__).resolve().parent))
import render_c as renderer

ROOT = Path("/etc/hhc-print")
DB = "/var/lib/hhc-print/receipts.sqlite"
RENDER = str(Path(renderer.__file__).resolve())


def require(ok):
    if not ok:
        raise ValueError("rejected")


def receipt(db, job, owner):
    row = db.execute("SELECT owner,state FROM jobs WHERE id=?", (job,)).fetchone()
    return row[1] if row and row[0] == owner else "not_found"


def submit(db, job, owner, proof, until, pdf, render, send):
    require(0 < until - time.time() <= 120 and pdf.startswith(b"%PDF-") and sha256(pdf).hexdigest() == proof)
    with db:
        db.execute("BEGIN IMMEDIATE")
        prior = db.execute("SELECT owner,proof,state FROM jobs WHERE id=?", (job,)).fetchone()
        if prior:
            require(prior[:2] == (owner, proof))
            return prior[2]
        # Even a newly issued ID must not repeat an unresolved delivery.
        pending = db.execute("SELECT original FROM jobs WHERE owner=? AND proof=? AND state='unknown' LIMIT 1",
                             (owner, proof)).fetchone()
        db.execute("INSERT INTO jobs VALUES (?,?,?,'unknown',?)", (job, owner, proof, pending[0] if pending else job))
        if pending:
            return "unknown"
    # Commit unknown before any output. A process crash is never retried.
    try:
        payload = render(pdf)
        require(time.time() < until)
    except Exception:
        state = "failed"
    else:
        try:
            state = "sent" if send(payload, until) else "failed"
        except Exception:
            return "unknown"
    with db:
        db.execute("UPDATE jobs SET state=? WHERE id=?", (state, job))
    return state


def open_db(path):
    db = sqlite3.connect(path)
    db.execute("PRAGMA synchronous=FULL")
    db.execute("CREATE TABLE IF NOT EXISTS jobs(id TEXT PRIMARY KEY,owner TEXT,proof TEXT,state TEXT,original TEXT NOT NULL)")
    db.execute("CREATE INDEX IF NOT EXISTS pending ON jobs(owner, proof) WHERE state='unknown'")
    return db


def render_c(pdf):
    # Only the independently approved local renderer may produce printer bytes.
    result = subprocess.run([sys.executable, "-IB", RENDER], input=pdf, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, timeout=10, check=True, env={})
    raw = result.stdout
    renderer.validate(raw, renderer.TRAY)
    return raw


def verify_paper(device):
    def read(key):
        conn = http.client.HTTPConnection(device, 80, timeout=2)
        try:
            conn.request("GET", "/home/api/" + key)
            response = conn.getresponse()
            require(response.status == 200)
            return json.loads(response.read(128 << 10))
        finally:
            conn.close()
    model = read("home-display-model")
    require(model["ExposingProductName"] == "Apeos C4571" and model["FinisherName"] == "GC")
    about = read("about")
    require(about["IPv4PrimaryAddress"] == device and about["DeviceStatus"] in ("READY", "READY_SAVE"))
    require({"Finisher C ROM", "Booklet ROM"} <= {v["Name"] for v in read("device-configuration")["SoftwareVersions"]})
    trays = read("paper-tray")["PaperTrays"]
    tray, = (t for t in trays if t["PhysicalNum"] == 3)
    require(not any(t["PhysicalNum"] != 3 and t["MediumSize"] == "A3" and t["Status"] == "READY"
                    for t in trays))
    require(tray["LogicalNum"] == 3 and tray["MediumSize"] == "A3" and tray["Color"] == "WHITE"
            and tray["MediumType"] == "lightWeight" and tray["Direction"] == "SEF"
            and tray["Status"] == "READY" and tray["Remaining"] > 0)


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        def one(key):
            value, = self.headers.get_all(key, [])
            return value

        try:
            require(self.path in ("/v1/submit", "/v1/status") and not self.headers.get_all("Transfer-Encoding"))
            require(one("Host") == "print-relay.internal:15446" and one("Content-Type") == "application/pdf")
            job, owner = one("X-Job"), one("X-Owner")
            require(uuid.UUID(job).version == 4 and str(uuid.UUID(job)) == job and re.fullmatch("[0-9a-f]{64}", owner))
            require(one("X-Profile") == self.server.profile)
            size = int(one("Content-Length"))
            if self.path == "/v1/status":
                require(size == 0)
                state = receipt(self.server.db, job, owner)
            else:
                require(0 < size <= 8 << 20)
                pdf = self.rfile.read(size)
                require(len(pdf) == size)
                state = submit(self.server.db, job, owner, one("X-Proof"), int(one("X-Until")),
                               pdf, self.server.prepare_job, self.server.send_job)
        except Exception:
            self.send_error(400)
            return
        self.send_response(200)
        self.send_header("X-Job", job)
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(state.encode("ascii"))


class Relay(HTTPServer):
    def get_request(self):
        conn, addr = super().get_request()
        if addr[0] != self.peer:
            conn.close()
            raise OSError("peer rejected")
        conn.settimeout(8)
        try:
            client = self.tls.wrap_socket(conn, server_side=True)
            if sha256(client.getpeercert(binary_form=True)).hexdigest() != self.client_pin:
                client.close()
                raise OSError("peer rejected")
            return client, addr
        except OSError:
            conn.close()
            raise

    def prepare_job(self, pdf):
        require(renderer.profile(IPv4Address(self.device)) == self.profile)
        payload = render_c(pdf)
        verify_paper(self.device)
        return payload

    def send_job(self, payload, until):
        remaining = until - time.time()
        if remaining <= 0:
            return False
        with socket.create_connection((self.device, 9100), timeout=min(5, remaining)) as conn:
            if time.time() >= until:
                return False
            conn.sendall(payload)
            return True


def endpoints(env):
    bind, device, peer = (IPv4Address(env[k]) for k in ("PRINT_BIND", "PRINT_DEVICE", "PRINT_BASTION"))
    tailnet = IPv4Network("100.64.0.0/10")
    require(bind in tailnet and peer in tailnet and bind != peer)
    require(any(device in IPv4Network(c) for c in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))
    return bind, device, peer


if __name__ == "__main__":
    os.umask(0o077)
    bind, device, peer = endpoints(os.environ)
    profile = renderer.profile(device)
    require(os.environ["PRINT_C_PROFILE"] == profile)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.minimum_version = ssl.TLSVersion.TLSv1_2
    tls.verify_mode = ssl.CERT_REQUIRED
    tls.load_verify_locations(ROOT / "client-ca.pem")
    tls.load_cert_chain(ROOT / "server.pem", ROOT / "server.key")
    with Relay((str(bind), 15446), Handler) as server:
        server.peer = str(peer)
        server.client_pin = os.environ["PRINT_CLIENT_SHA256"]
        require(re.fullmatch("[0-9a-f]{64}", server.client_pin))
        server.tls, server.db = tls, open_db(DB)
        server.profile, server.device = profile, str(device)
        server.serve_forever()
