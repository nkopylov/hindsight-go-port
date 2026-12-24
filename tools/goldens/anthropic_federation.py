"""Records how the Anthropic SDK of the original's uv.lock (0.99.0) signs in by Workload Identity Federation.

Run it in an environment with anthropic==0.99.0: python tools/goldens/anthropic_federation.py
It writes testdata/llm/anthropic-federation/cases.json.
"""

import asyncio
import json
import os
import pathlib
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import anthropic

OUT = pathlib.Path(__file__).resolve().parents[2] / "testdata/llm/anthropic-federation/cases.json"
FEDERATION = {"ANTHROPIC_FEDERATION_RULE_ID": "fdrl_1", "ANTHROPIC_ORGANIZATION_ID": "org-1"}
OK = {"status": 200, "body": {"access_token": "token-1", "token_type": "Bearer", "expires_in": 3600}}
AGAIN = {"status": 200, "body": {"access_token": "token-2", "token_type": "Bearer", "expires_in": 3600}}
DENIED = {"status": 401, "body": {"type": "error", "error": {"type": "authentication_error", "message": "Authentication failed"}, "request_id": "r"}}


def soon(seconds):
    return {"status": 200, "body": {"access_token": "token-1", "token_type": "Bearer", "expires_in": seconds}}


# file: what the identity token file holds, null when there is none. calls: how many messages are sent.
CASES = {
    "file": {"file": "jwt-1\n", "answers": [OK], "calls": 2},
    "variable": {"env": {"ANTHROPIC_IDENTITY_TOKEN": "jwt-env"}, "answers": [OK], "calls": 1},
    "file-wins": {"file": "jwt-1", "env": {"ANTHROPIC_IDENTITY_TOKEN": "jwt-env"}, "answers": [OK], "calls": 1},
    "account-and-workspace": {"file": "jwt-1", "env": {"ANTHROPIC_SERVICE_ACCOUNT_ID": "svac_1", "ANTHROPIC_WORKSPACE_ID": "wrkspc_1"},
                              "answers": [OK], "calls": 1},
    "empty-workspace": {"file": "jwt-1", "env": {"ANTHROPIC_WORKSPACE_ID": ""}, "answers": [OK], "calls": 1},
    "beta-header": {"file": "jwt-1", "headers": {"anthropic-beta": "a-1,b-2"}, "answers": [OK], "calls": 1},
    "own-authorization": {"file": "jwt-1", "headers": {"Authorization": "Bearer gateway"}, "answers": [], "calls": 1},
    "refresh-now": {"file": "jwt-1", "answers": [soon(20), AGAIN], "calls": 2},
    "refresh-early": {"file": "jwt-1", "answers": [soon(100), AGAIN], "calls": 2},
    "refresh-early-fails": {"file": "jwt-1", "answers": [soon(100), {"status": 500, "body": {"error": "down"}}], "calls": 3},
    "refresh-now-fails": {"file": "jwt-1", "answers": [soon(20), {"status": 500, "body": {"error": "down"}}], "calls": 2},
    "denied-once": {"file": "jwt-1", "answers": [DENIED, OK], "calls": 1},
    "denied": {"file": "jwt-1", "answers": [DENIED, DENIED], "calls": 1},
    "denied-workspace": {"file": "jwt-1", "env": {"ANTHROPIC_WORKSPACE_ID": "wrkspc_1"}, "answers": [DENIED, DENIED], "calls": 1},
    "error-text": {"file": "jwt-1", "answers": [{"status": 503, "text": "x" * 300}], "calls": 1},
    "error-id": {"file": "jwt-1", "answers": [{"status": 400, "body": {"error": "invalid_request", "error_description": "bad rule", "assertion": "secret"},
                                               "request_id": "req_1"}], "calls": 1},
    "not-json": {"file": "jwt-1", "answers": [{"status": 200, "text": "<html>"}], "calls": 1},
    "token-type": {"file": "jwt-1", "answers": [{"status": 200, "body": {"access_token": "t", "token_type": "mac", "expires_in": 1}}], "calls": 1},
    "no-token": {"file": "jwt-1", "answers": [{"status": 200, "body": {"expires_in": 3600}}], "calls": 1},
    "no-lifetime": {"file": "jwt-1", "answers": [{"status": 200, "body": {"access_token": "t"}}], "calls": 1},
    "lifetime-text": {"file": "jwt-1", "answers": [{"status": 200, "body": {"access_token": "token-1", "expires_in": "3600"}}], "calls": 2},
    "empty-file": {"file": " \n", "answers": [], "calls": 1},
    "no-file": {"file": None, "answers": [], "calls": 1},
    "too-long": {"file": "x" * 16385, "answers": [], "calls": 1},
}


def run(case):
    seen, answers = [], list(case["answers"])

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            body = self.rfile.read(int(self.headers["Content-Length"])).decode()
            request = {"path": self.path}
            names = ("authorization", "x-api-key", "anthropic-beta", "content-type")
            if self.path == "/v1/oauth/token":
                names += ("user-agent", "accept")
                request["body"] = body
                answer = answers.pop(0)
            else:
                answer = {"status": 200, "body": {"id": "m", "type": "message", "role": "assistant", "model": "m", "stop_reason": "end_turn",
                                                  "content": [{"type": "text", "text": "ok"}], "usage": {"input_tokens": 1, "output_tokens": 1}}}
            request["headers"] = {k: self.headers[k] for k in names if self.headers[k] is not None}
            seen.append(request)
            data = (answer["text"] if "text" in answer else json.dumps(answer["body"])).encode()
            self.send_response(answer["status"])
            self.send_header("Content-Type", "text/html" if "text" in answer else "application/json")
            self.send_header("Content-Length", str(len(data)))
            if "request_id" in answer:
                self.send_header("Request-Id", answer["request_id"])
            self.end_headers()
            self.wfile.write(data)

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{server.server_port}"
    errors = []
    with tempfile.TemporaryDirectory() as tmp:
        env = {"HOME": tmp, **FEDERATION, **case.get("env", {})}
        path = os.path.join(tmp, "token")
        if "file" in case:
            env["ANTHROPIC_IDENTITY_TOKEN_FILE"] = path
            if case["file"] is not None:
                pathlib.Path(path).write_text(case["file"])
        for name in [n for n in os.environ if n.startswith("ANTHROPIC_")]:
            del os.environ[name]
        os.environ.update(env)

        async def calls():
            client = anthropic.AsyncAnthropic(base_url=base, max_retries=0, default_headers=case.get("headers"))
            for _ in range(case["calls"]):
                try:
                    await client.messages.create(model="m", max_tokens=5, messages=[{"role": "user", "content": "hi"}])
                    errors.append(None)
                except Exception as e:
                    text = str(e).replace(base, "BASE").replace(path, "FILE")
                    errors.append({"class": type(e).__name__, "text": text, "status": getattr(e, "status_code", None)})
            await client.close()

        asyncio.run(calls())
        for name in env:
            if name.startswith("ANTHROPIC_"):
                del os.environ[name]
    server.shutdown()
    return {**case, "requests": seen, "errors": errors}


assert anthropic.__version__ == "0.99.0", anthropic.__version__
OUT.write_text(json.dumps({name: run(case) for name, case in CASES.items()}, indent=1, ensure_ascii=False) + "\n")
