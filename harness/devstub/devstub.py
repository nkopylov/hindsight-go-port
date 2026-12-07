"""Deterministic /v1/embeddings upstream for exact-mock runs. Not the system-tests stub: see README.md."""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import math
import re
import struct
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DIMENSION = 1536
TEXT_SLOTS = 4
TEXT_WEIGHT = 0.25
_TOKEN_RE = re.compile(r"\w+")


def tokenize(text: str) -> list[str]:
    return _TOKEN_RE.findall(text.casefold())


def _hash64(data: bytes) -> int:
    return int.from_bytes(hashlib.blake2b(data, digest_size=8).digest(), "big")


def embed(text: str, dimension: int = DIMENSION) -> list[float]:
    """lexical.py's token slots plus slots from a hash of the whole text, L2-normalised, float32-rounded."""
    vector = [0.0] * dimension
    for token in tokenize(text):
        value = _hash64(token.encode("utf-8"))
        vector[value % dimension] += 1.0
        vector[(value >> 32) % dimension] += 0.5
    digest = hashlib.blake2b(text.encode("utf-8", "surrogatepass"), digest_size=8 * TEXT_SLOTS).digest()
    for i in range(TEXT_SLOTS):
        vector[int.from_bytes(digest[8 * i : 8 * i + 8], "big") % dimension] += TEXT_WEIGHT
    norm = math.sqrt(sum(c * c for c in vector))
    packed = struct.pack(f"<{dimension}f", *(c / norm for c in vector))
    return list(struct.unpack(f"<{dimension}f", packed))


def encode(vector: list[float], encoding_format: str | None) -> str | list[float]:
    if encoding_format == "base64":
        return base64.b64encode(struct.pack(f"<{len(vector)}f", *vector)).decode("ascii")
    return vector


def answer(body: dict) -> dict:
    inputs = body["input"]
    if isinstance(inputs, str):
        inputs = [inputs]
    dimension = int(body.get("dimensions") or DIMENSION)
    data, tokens = [], 0
    for i, text in enumerate(inputs):
        tokens += len(tokenize(text))
        data.append({"object": "embedding", "index": i, "embedding": encode(embed(text, dimension), body.get("encoding_format"))})
    return {"object": "list", "data": data, "model": body.get("model", ""), "usage": {"prompt_tokens": tokens, "total_tokens": tokens}}


class _Handler(BaseHTTPRequestHandler):
    def do_POST(self) -> None:  # noqa: N802
        if self.path.rstrip("/") not in ("/v1/embeddings", "/embeddings"):
            self.send_error(404)
            return
        try:
            body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
            out = json.dumps(answer(body), ensure_ascii=False).encode("utf-8")
            status = 200
        except (ValueError, KeyError, TypeError) as e:
            out, status = json.dumps({"error": {"message": str(e), "type": "invalid_request_error"}}).encode(), 400
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)

    def log_message(self, format: str, *args: object) -> None:  # noqa: A002
        pass


def serve(host: str, port: int) -> ThreadingHTTPServer:
    return ThreadingHTTPServer((host, port), _Handler)


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=0)
    args = ap.parse_args()
    server = serve(args.host, args.port)
    print(f"devstub listening on http://{args.host}:{server.server_address[1]}/v1", flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
