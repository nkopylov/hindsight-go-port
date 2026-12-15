#!/usr/bin/env python3
"""Stand-in server for the systemd container test: stub.py python|go.

Listens on HINDSIGHT_API_HOST:HINDSIGHT_API_PORT and writes its HINDSIGHT_* environment to
/home/openclaw/<role>-env.json. The Python role answers every request 200. The Go role answers /health,
/v1/version and recall 200 (recall 500 while /home/openclaw/go-stub-recall-500 exists), /mcp 200 unless
HINDSIGHT_GO_SERVE_MCP is false, and anything else 501.
"""

import json
import os
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROLE = sys.argv[1]


class Handler(BaseHTTPRequestHandler):
    def send(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def route(self):
        path = self.path.split("?")[0]
        if ROLE == "python":
            return self.send(200, {"served_by": "python", "path": path})
        if path in ("/health", "/v1/version"):
            return self.send(200, {"served_by": "go"})
        if path.endswith("/memories/recall"):
            if os.path.exists("/home/openclaw/go-stub-recall-500"):
                return self.send(500, {"detail": "stub failure"})
            return self.send(200, {"results": [], "served_by": "go"})
        if (path == "/mcp" or path.startswith("/mcp/")) and os.environ.get("HINDSIGHT_GO_SERVE_MCP") != "false":
            return self.send(200, {"served_by": "go"})
        return self.send(501, {"detail": "Not implemented yet"})

    def do_GET(self):
        self.route()

    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        self.route()

    def log_message(self, *args):
        pass


env = {k: v for k, v in os.environ.items() if k.startswith("HINDSIGHT") or k == "GOMEMLIMIT"}
with open(f"/home/openclaw/{ROLE}-env.json", "w") as f:
    json.dump(env, f, sort_keys=True)
ThreadingHTTPServer((os.environ.get("HINDSIGHT_API_HOST", "127.0.0.1"), int(os.environ["HINDSIGHT_API_PORT"])), Handler).serve_forever()
