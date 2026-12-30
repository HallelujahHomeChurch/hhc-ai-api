"""Loopback only. No shared volume, provider keys or storage credentials."""
import base64
import subprocess
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

# The isolated interpreter ignores the script directory. Load only the fixed,
# image-owned directory, which the non-root worker cannot change.
sys.path.insert(0, str(Path(__file__).resolve().parent))
from weekly_snapshot import MAX_SNAPSHOT, decode, encode, query_published


def query_weekly(source):
    request = decode(source)
    if type(request) is not dict or set(request) != {"issue", "snapshot"} or not isinstance(request["snapshot"], str):
        raise ValueError()
    snapshot = base64.b64decode(request["snapshot"], validate=True)
    return encode(query_published(snapshot, request["issue"]))


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        try:
            self.connection.settimeout(10)
            n = int(self.headers["Content-Length"])
            if self.path not in ("/convert", "/weekly/query") or not 0 < n <= 12 << 20:
                raise ValueError()
            if self.path == "/weekly/query" and (n > (MAX_SNAPSHOT + 2) // 3 * 4 + 256 or self.headers.get("Content-Type") != "application/json"):
                raise ValueError()
            source = self.rfile.read(n)
            if len(source) != n:
                raise ValueError()
            if self.path == "/weekly/query":
                body = query_weekly(source)
            else:
                result = subprocess.run(
                    [sys.executable, "-IB", "convert.py"], input=source, env={},
                    timeout=15, check=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                )
                body = result.stdout
        except Exception:
            self.send_error(422)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        if self.path == "/weekly/query":
            self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    if sys.argv[1:] == ["--weekly-query"]:
        from convert import restrict
        restrict()
        limit = (MAX_SNAPSHOT + 2) // 3 * 4 + 256
        source = sys.stdin.buffer.read(limit + 1)
        if not 0 < len(source) <= limit:
            raise ValueError()
        sys.stdout.buffer.write(query_weekly(source))
    else:
        HTTPServer(("127.0.0.1", 8084), Handler).serve_forever()
