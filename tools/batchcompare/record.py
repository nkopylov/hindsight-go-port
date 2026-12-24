"""Records what Hindsight's providers send to a Batch API and make of the answers, for the Go tests.

    PYTHONPATH= .venv-ref/bin/python tools/batchcompare/record.py testdata/llm/batch

A case is submit, status and results against scripted answers, each step with what it returned or raised.
"""

import asyncio
import json
import os
import re
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

KEY = "HINDSIGHT_API_LLM_"
SCHEMA = {"type": "object", "properties": {"facts": {"type": "array", "items": {"type": "string"}}}, "required": ["facts"], "additionalProperties": False}


def body(user, **more):
    strict = more.pop("strict", False)
    return {"model": "m", "messages": [{"role": "system", "content": "Be brief — «è»."}, {"role": "user", "content": user}], **more,
            "response_format": {"type": "json_schema", "json_schema": {"name": "facts", "schema": SCHEMA, "strict": strict}}}  # fmt: skip


REQUESTS = [["chunk_0", body("Zoë <b> \u2028 fixed it.", temperature=0.1, max_completion_tokens=100)], ["chunk_1", body("Second\n\"one\"")]]
STRICT = [["chunk_0", body("One.", strict=True, max_completion_tokens=70000)]]


def jsonl(*lines):
    return "\n".join(x if isinstance(x, str) else json.dumps(x) for x in lines)


def chat(content, **usage):
    return {"choices": [{"message": {"role": "assistant", "content": content}}], "usage": {"prompt_tokens": 10, "completion_tokens": 4, "total_tokens": 14} | usage}


# --- OpenAI, Groq

FILE = {"id": "file-1", "object": "file", "bytes": 1, "created_at": 1, "filename": "f", "purpose": "batch", "status": "processed"}


def job(status, **more):
    return {"id": "batch_1", "object": "batch", "endpoint": "/v1/chat/completions", "input_file_id": "file-1", "completion_window": "24h", "status": status, "created_at": 1,
            "request_counts": {"total": 2, "completed": 1, "failed": 1}} | more  # fmt: skip


def row(id, **more):
    return {"id": "r", "custom_id": id, "error": None} | more


OPENAI_LINES = jsonl(
    row("chunk_1", response={"status_code": 200, "body": chat("a", prompt_tokens_details={"cached_tokens": 3}, completion_tokens_details={"reasoning_tokens": 2})}), "",
    row("chunk_0", response={"status_code": 200, "body": chat([{"type": "text", "text": "in "}, {"type": "text", "text": "blocks"}])}),
    row("chunk_2", response={"status_code": 500, "body": {"error": {"message": "it's broken", "code": None}}}),
    row("chunk_3", response=None, error={"code": "batch_expired", "message": "Too late."}),
    row("chunk_4", response={"body": {"choices": [], "usage": None}}), row("chunk_5", response={"body": {"choices": [{"message": {"content": None}}]}}))  # fmt: skip
OPENAI = [FILE, job("validating")]
OPENAI_CASES = {
    "results": (REQUESTS, [*OPENAI, job("completed", output_file_id="out"), job("completed", output_file_id="out"), OPENAI_LINES]),
    "running": (REQUESTS, [*OPENAI, job("finalizing", request_counts=None), job("finalizing")]),
    "failed": (REQUESTS, [*OPENAI, *[job("failed", errors={"object": "list", "data": [{"code": "bad", "line": 3, "message": "it's \"bad\"", "param": None}, {"message": "x", "more": 1}]})] * 2]),
    "no-output": (REQUESTS, [*OPENAI, *[job("completed", output_file_id=None, error_file_id="errors")] * 2]),
    "refused-upload": (REQUESTS, [{"status": 401, "body": {"error": {"message": "Incorrect API key provided.", "type": "invalid_request_error"}}}]),
    "refused-create": (REQUESTS, [FILE, {"status": 429, "body": {"error": {"message": "Enqueued token limit reached", "code": "token_limit_exceeded"}}}]),
    "lost": (REQUESTS, [*OPENAI, *[{"status": 404, "body": {"error": {"message": "No batch found"}}}] * 2]),
    "bad-lines": (REQUESTS, [*OPENAI, *[job("completed", output_file_id="out")] * 2, "{not json"]),
}

# --- Anthropic


def message_batch(status, **more):
    return {"id": "msgbatch_1", "type": "message_batch", "processing_status": status, "request_counts": {"processing": 1, "succeeded": 2, "errored": 3, "canceled": 4, "expired": 5},
            "ended_at": None, "created_at": "2026-01-01T00:00:00Z", "expires_at": "2026-01-01T00:00:00Z", "archived_at": None, "cancel_initiated_at": None, "results_url": None} | more  # fmt: skip


def message(*content):
    return {"id": "msg", "type": "message", "role": "assistant", "model": "claude", "stop_reason": "end_turn", "stop_sequence": None, "content": list(content),
            "usage": {"input_tokens": 9, "output_tokens": 5, "cache_read_input_tokens": 7, "cache_creation_input_tokens": 2}}  # fmt: skip


def failed(type, message, **more):
    return {"type": "errored", "error": {"type": "error", "error": {"type": type, "message": message}} | more}


JSONL = {"headers": {"Content-Type": "application/x-jsonl"}}
ENDED = message_batch("ended", results_url="{url}/v1/messages/batches/msgbatch_1/results")
ANTHROPIC_LINES = jsonl(*({"custom_id": f"chunk_{i}", "result": r} for i, r in enumerate([
    {"type": "succeeded", "message": message({"type": "text", "text": "a"}, {"type": "text", "text": "b"})},
    {"type": "succeeded", "message": message()},
    *(failed(t, "it's bad") for t in "invalid_request_error authentication_error billing_error permission_error not_found_error rate_limit_error timeout_error api_error overloaded_error new_error".split()),
    failed("api_error", "x", request_id="req_1"), {"type": "canceled"}, {"type": "expired"}])))  # fmt: skip
ANTHROPIC_CASES = {
    "results": (REQUESTS, [message_batch("in_progress"), ENDED, ENDED, ENDED, JSONL | {"body": ANTHROPIC_LINES}]),
    "strict": (STRICT, [message_batch("in_progress"), message_batch("canceling"), message_batch("canceling")]),
    "no-system": ([["chunk_0", {"model": "m", "messages": [{"role": "user", "content": "x"}], "response_format": REQUESTS[0][1]["response_format"]}]], [message_batch("in_progress")] * 3),
    "refused": (REQUESTS, [{"status": 400, "body": {"type": "error", "error": {"type": "invalid_request_error", "message": "requests: too many"}}}]),
    "bad-lines": (REQUESTS, [message_batch("in_progress"), ENDED, ENDED, ENDED, JSONL | {"body": "{not json"}]),
}

# --- Gemini


def gemini_job(state, **more):
    return {"name": "batches/b1", "metadata": {"model": "models/m", "state": state, "createTime": "2026-01-01T00:00:00Z", "name": "batches/b1"} | more}


SESSION = {"headers": {"X-Goog-Upload-URL": "{url}/session"}, "body": {}}
UPLOADED = {"headers": {"X-Goog-Upload-Status": "final"}, "body": {"file": {"name": "files/f1", "state": "ACTIVE"}}}
GEMINI = [SESSION, UPLOADED, gemini_job("BATCH_STATE_PENDING")]
DONE = gemini_job("BATCH_STATE_SUCCEEDED", output={"responsesFile": "files/out"}, batchStats={"requestCount": "2", "successfulRequestCount": "2"})
GEMINI_LINES = jsonl(
    {"key": "chunk_1", "response": {"candidates": [{"content": {"parts": [{"text": "a"}, {"text": "b"}]}}],
                                    "usageMetadata": {"promptTokenCount": 9, "candidatesTokenCount": 5, "totalTokenCount": 17, "thoughtsTokenCount": 3, "cachedContentTokenCount": 2}}},
    {"custom_id": "chunk_0", "response": {"candidates": []}}, {"key": "chunk_2", "error": {"code": 503, "message": "it's busy"}}, {"key": "chunk_3"})  # fmt: skip
GEMINI_CASES = {
    "results": (REQUESTS, [*GEMINI, DONE, DONE, GEMINI_LINES]),
    "strict": (STRICT, [*GEMINI, *[gemini_job("BATCH_STATE_PARTIALLY_SUCCEEDED", output={"responsesFile": "files/out"})] * 2, ""]),
    "failed": (REQUESTS, [*GEMINI, *[gemini_job("BATCH_STATE_FAILED") | {"done": True, "error": {"code": 13, "message": "internal"}}] * 2]),
    "expired": (REQUESTS, [*GEMINI, *[gemini_job("BATCH_STATE_EXPIRED")] * 2]),
    "cancelling": (REQUESTS, [*GEMINI, *[gemini_job("BATCH_STATE_CANCELLING")] * 2]),
    "running": (REQUESTS, [*GEMINI, *[gemini_job("BATCH_STATE_RUNNING")] * 2]),
    "no-output": (REQUESTS, [*GEMINI, *[gemini_job("BATCH_STATE_SUCCEEDED")] * 2]),
    "refused-upload": (REQUESTS, [{"status": 403, "body": {"error": {"code": 403, "message": "No.", "status": "PERMISSION_DENIED"}}}]),
    "no-session": (REQUESTS, [{"body": {}}]),
    "upload-not-final": (REQUESTS, [SESSION, {"headers": {"X-Goog-Upload-Status": "active"}, "body": {}}]),
    "upload-cancelled": (REQUESTS, [SESSION, {"headers": {"X-Goog-Upload-Status": "cancelled"}, "body": {}}]),
    "refused-create": (REQUESTS, [SESSION, UPLOADED, {"status": 429, "body": {"error": {"code": 429, "message": "Quota.", "status": "RESOURCE_EXHAUSTED"}}}]),
}

# --- Fireworks


def fireworks_job(state, **more):
    return {"name": "accounts/acct/batchInferenceJobs/j1", "state": state, "createTime": "2099-01-01T00:00:00Z", "outputDatasetId": "accounts/acct/datasets/out/",
            "jobProgress": {"totalInputRequests": "2", "successfullyProcessedRequests": 1}} | more  # fmt: skip


FIREWORKS = [{}, {}, fireworks_job("JOB_STATE_VALIDATING")]
SIGNED = {"filenameToSignedUrls": {"results.jsonl": "{url}/signed/r?sig=a%2Bb%3D", "errors.jsonl": "{url}/signed/e"}}
FIREWORKS_CASES = {
    "results": (REQUESTS, [*FIREWORKS, *[fireworks_job("JOB_STATE_COMPLETED")] * 2, SIGNED,
                           jsonl({"custom_id": "chunk_1", "response": chat("a")}, {"custom_id": "chunk_0", "response": {"body": chat("b")}}, {"custom_id": "chunk_3", "body": chat("c")}),
                           jsonl({"custom_id": "chunk_2", "error": {"message": "it's bad"}})]),
    "unnamed": (REQUESTS, [{}, {}, {}, *[fireworks_job("COMPLETED", outputDatasetId=None)] * 2]),
    "failed": (REQUESTS, [*FIREWORKS, *[fireworks_job("FAILED", status={"code": "INTERNAL", "message": "it broke"})] * 2]),
    "cancelled": (REQUESTS, [*FIREWORKS, *[fireworks_job("canceled", jobProgress=None)] * 2]),
    "stuck": (REQUESTS, [*FIREWORKS, *[fireworks_job("JOB_STATE_PENDING", createTime="2026-01-01T00:00:00.123456Z")] * 2]),
    "no-files": (REQUESTS, [*FIREWORKS, *[fireworks_job("JOB_STATE_COMPLETED")] * 2, {"filenameToSignedUrls": {}}]),
    "refused": (REQUESTS, [{"status": 403, "body": "no batches for you"}]),
}

CASES = {
    "openai": ({KEY + "PROVIDER": "openai", KEY + "BASE_URL": "{url}/v1", KEY + "MODEL": "gpt-6-luna"}, OPENAI_CASES),
    "groq": ({KEY + "PROVIDER": "groq", KEY + "BASE_URL": "{url}/v1?api-version=2", KEY + "MODEL": "m", KEY + "DEFAULT_HEADERS": '{"X-Team": "a"}'}, {"results": OPENAI_CASES["results"]}),
    "anthropic": ({KEY + "PROVIDER": "anthropic", KEY + "BASE_URL": "{url}", KEY + "MODEL": "claude-sonnet-5-6", KEY + "EXTRA_BODY": '{"output_config": {"effort": "low"}, "top_k": 5}'}, ANTHROPIC_CASES),
    "gemini": ({KEY + "PROVIDER": "gemini", KEY + "MODEL": "gemini-3.5-flash", "GOOGLE_GEMINI_BASE_URL": "{url}"}, GEMINI_CASES),
    "fireworks": ({KEY + "PROVIDER": "fireworks", KEY + "BASE_URL": "{url}/v1", KEY + "MODEL": "accounts/fireworks/models/m", "HINDSIGHT_API_FIREWORKS_ACCOUNT_ID": "acct",
                   "HINDSIGHT_API_FIREWORKS_BATCH_BASE_URL": "{url}/"}, FIREWORKS_CASES),
    "fireworks-no-account": ({KEY + "PROVIDER": "fireworks", KEY + "MODEL": "accounts/fireworks/models/m"}, {"refused": (REQUESTS, [])}),
}  # fmt: skip


class Scripted(BaseHTTPRequestHandler):
    replies, seen, url = [], [], ""

    def do_GET(self):
        self.answer(b"")

    def do_POST(self):
        if "chunked" in self.headers.get("Transfer-Encoding", ""):
            raw = b""
            while size := int(self.rfile.readline(), 16):
                raw += self.rfile.read(size)
                self.rfile.readline()
            self.rfile.readline()
        else:
            raw = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        self.answer(raw)

    def answer(self, raw):
        kind, body = self.headers.get("Content-Type", ""), raw.decode()
        if kind.startswith("multipart/"):
            boundary = re.search(r'boundary="?([^";]+)', kind)[1]
            body, kind = body.replace(boundary, "BOUNDARY"), "multipart/form-data"
            body = re.sub(r"(Content-Type: \S+\r\n)(Content-Disposition: .*\r\n)", r"\2\1", body)
        skip = ("host", "connection", "accept-encoding", "content-length", "content-type", "transfer-encoding", "user-agent", "x-goog-api-client")
        headers = {k: v for k, v in sorted((k.lower(), v) for k, v in self.headers.items()) if k not in skip and not k.startswith("x-stainless-") and v != "*/*"}
        self.seen.append({"method": self.command, "path": hide(self.path, self.url), "type": kind, "headers": headers, "body": hide(body, self.url)})
        reply = self.replies[len(self.seen) - 1]
        if not isinstance(reply, dict) or not reply.keys() & {"status", "headers", "body"} or "name" in reply or "object" in reply:
            reply = {"body": reply}
        out = reply["body"]
        out = (out if isinstance(out, str) else json.dumps(out)).replace("{url}", self.url).encode()
        self.send_response(reply.get("status", 200) if isinstance(reply.get("status", 200), int) else 200)
        for k, v in {"Content-Type": "application/json", "Content-Length": str(len(out)), **reply.get("headers", {})}.items():
            self.send_header(k, v.replace("{url}", self.url))
        self.end_headers()
        self.wfile.write(out)

    def log_message(self, *args):
        pass


def hide(text, url):
    return re.sub(r"hs-batch-(in|out)-[0-9a-f]{32}", r"hs-batch-\1-<id>", text).replace(url, "{url}")


async def record(env, requests, url):
    from hindsight_api.config import clear_config_cache
    from hindsight_api.engine.llm_interface import BatchRequest
    from hindsight_api.engine.llm_wrapper import LLMProvider

    for k in [k for k in os.environ if k.startswith(("HINDSIGHT_", "GOOGLE_"))]:
        del os.environ[k]
    os.environ.update({k: v.replace("{url}", url) for k, v in env.items()} | {KEY + "API_KEY": "secret"})
    clear_config_cache()
    llm = LLMProvider.from_env()._provider_impl
    out = {}

    async def step(name, call):
        try:
            v = await call
        except Exception as e:
            out[name] = {"class": type(e).__name__, "error": hide(str(e), url)}
            return None
        out[name] = [x.model_dump() for x in v] if isinstance(v, list) else v if isinstance(v, str) else v.model_dump()
        return v

    batch = await step("submit", llm.submit_batch([BatchRequest(custom_id=i, body=b) for i, b in requests]))
    if batch:
        id = batch.batch_id
        await step("status", llm.get_batch_status(id))
        await step("results", llm.retrieve_batch_results(id))
    out = json.loads(hide(json.dumps(out), url))
    return {"account": llm.batch_account_key.replace(url, "{url}"), **out}


def main():
    dir = Path(sys.argv[1])
    dir.mkdir(parents=True, exist_ok=True)
    server = ThreadingHTTPServer(("127.0.0.1", 0), Scripted)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    Scripted.url = f"http://127.0.0.1:{server.server_address[1]}"
    for provider, (env, cases) in CASES.items():
        for name, (requests, replies) in cases.items():
            Scripted.seen, Scripted.replies = [], replies
            out = asyncio.run(record(env, requests, Scripted.url))
            if provider == "anthropic" and len(replies) == 5:  # the SDK asks for the batch once more, the port does not
                replies.pop(2), Scripted.seen.pop(3)
            case = {"env": env, "requests": requests, "replies": replies, "seen": Scripted.seen, "out": out}
            (dir / f"{provider}-{name}.json").write_text(json.dumps(case, indent=1, ensure_ascii=False) + "\n")
            print(provider, name, json.dumps({k: v if k != "account" else "" for k, v in out.items()}, ensure_ascii=False)[:600])


if __name__ == "__main__":
    main()
