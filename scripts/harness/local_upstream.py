"""Keyless record upstream for the local model (catch-up 1.3.3, decision D-4).

    python3 -I scripts/harness/local_upstream.py --port 9942 \
        --chat http://127.0.0.1:9941/v1 --emb http://127.0.0.1:9943/v1

hsrun --upstream http://127.0.0.1:9942/v1 records through it: chat completions go to a llama.cpp server,
embeddings to hsfakellm (devstub vectors). The chat answer is normalized before hsreplay stores it: "model" is
the requested model (the profile's, so recording keys and replies name the prod model), "id" is a hash of the
request, "created" is 0, and llama.cpp's "timings", "system_fingerprint" and local model path are dropped.
Greedy decoding can loop until the token limit: a reply is capped at FIRST_CAP tokens, and one that stops on
"length" is asked again with sampling (fixed seeds), so a recording does not keep a runaway reply.
"""

import argparse
import hashlib
import json
import sys
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

USAGE_KEYS = ("prompt_tokens", "completion_tokens", "total_tokens")
FIRST_CAP = 16384
RESAMPLE = ({"temperature": 0.7, "top_p": 0.8, "top_k": 20, "presence_penalty": 1.5, "seed": 1},
            {"temperature": 0.7, "top_p": 0.8, "top_k": 20, "presence_penalty": 1.5, "seed": 2})


def forward(url, body, headers):
    req = urllib.request.Request(url, data=body, method="POST", headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=3600) as r:
            return r.status, r.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()


def chat(url, body, headers):
    req = json.loads(body)
    limit = req.get("max_completion_tokens") or req.get("max_tokens")
    attempts = [{}] + list(RESAMPLE)
    for extra in attempts:
        sent = dict(req, **extra)
        sent["max_completion_tokens"] = min(limit, FIRST_CAP) if limit else FIRST_CAP
        sent.pop("max_tokens", None)
        status, raw = forward(url, json.dumps(sent).encode(), headers)
        if status != 200:
            return status, raw
        finish = json.loads(raw)["choices"][0].get("finish_reason")
        if finish != "length":
            return status, raw
    return status, raw


def normalize(req_body, status, raw):
    if status != 200:
        return raw
    req = json.loads(req_body)
    out = json.loads(raw)
    out["id"] = "chatcmpl-local-" + hashlib.sha256(req_body).hexdigest()[:24]
    out["created"] = 0
    out["model"] = req.get("model", "")
    out.pop("timings", None)
    out.pop("system_fingerprint", None)
    if isinstance(out.get("usage"), dict):
        out["usage"] = {k: out["usage"][k] for k in USAGE_KEYS if k in out["usage"]}
    return json.dumps(out, ensure_ascii=False).encode()


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument("--port", type=int, required=True)
    ap.add_argument("--chat", required=True, help="chat-completions base URL ending in /v1")
    ap.add_argument("--emb", required=True, help="embeddings base URL ending in /v1")
    a = ap.parse_args(argv)

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
            headers = {"Content-Type": "application/json"}
            if self.path.endswith("/embeddings"):
                status, raw = forward(a.emb + "/embeddings", body, headers)
            elif self.path.endswith("/chat/completions"):
                status, raw = chat(a.chat + "/chat/completions", body, headers)
                raw = normalize(body, status, raw)
            else:
                status, raw = 404, b'{"error":{"message":"not found"}}'
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def log_message(self, fmt, *args):
            pass

    ThreadingHTTPServer(("127.0.0.1", a.port), Handler).serve_forever()


if __name__ == "__main__":
    main(sys.argv[1:])
