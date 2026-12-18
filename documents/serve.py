"""Loopback only. No shared volume, provider keys or storage credentials."""
import subprocess
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        try:
            self.connection.settimeout(10)
            n = int(self.headers["Content-Length"])
            if self.path != "/convert" or not 0 < n <= 12 << 20:
                raise ValueError()
            source = self.rfile.read(n)
            if len(source) != n:
                raise ValueError()
            result = subprocess.run(
                [sys.executable, "-IB", "convert.py"], input=source, env={},
                timeout=15, check=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
            )
        except Exception:
            self.send_error(422)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(result.stdout)


if __name__ == "__main__":
    HTTPServer(("127.0.0.1", 8084), Handler).serve_forever()
