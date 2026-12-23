"""The batch APIs of OpenAI, Groq, Anthropic, Gemini and Fireworks, their chat calls and an embedder, answered from the
request alone. The first path segment names the caller; what each caller sent is kept in Fake.seen.

A batch's id is a hash of its content, so two servers get equal ids only for equal requests. A word in a chunk decides
its answer: see facts() and results(). A batch whose text has a "HOLDn" word runs until Fake.release has (caller, word).
A batch submitted a second time does not fail.
"""

import hashlib
import json
import re
import sys
import threading
import time
from email.parser import BytesParser
from email.policy import HTTP
from http.server import BaseHTTPRequestHandler
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "kbcompare"))
from compare import vector  # noqa: E402

OLD = "2026-01-01T00:00:00Z"
STATES = {
    "openai": {"run": "in_progress", "done": "completed", "FAILBATCH": "failed", "EXPIREBATCH": "expired", "CANCELBATCH": "cancelled"},
    "anthropic": {"run": "in_progress", "done": "ended"},
    "gemini": {"run": "JOB_STATE_RUNNING", "done": "JOB_STATE_SUCCEEDED", "FAILBATCH": "JOB_STATE_FAILED",
               "EXPIREBATCH": "JOB_STATE_EXPIRED", "CANCELBATCH": "JOB_STATE_CANCELLED"},
    "fireworks": {"run": "RUNNING", "done": "JOB_STATE_COMPLETED", "FAILBATCH": "FAILED", "EXPIREBATCH": "JOB_STATE_EXPIRED",
                  "CANCELBATCH": "CANCELLED"},
}  # fmt: skip


def text_of(request):
    """The chunk in the user turn of one request of any provider."""
    if "contents" in request:
        user = "".join(p["text"] for p in request["contents"][-1]["parts"])
    else:
        user = request["messages"][-1]["content"]
    return re.search(r"\nContent:\n(.*?)(?:\n\n(?:AFTER THIS CHUNK|Extract facts ONLY|Write each fact)|\Z)", user, re.S)[1].strip()


def facts(text):
    """The model's reply for a chunk."""
    if "BADJSON" in text:
        return "I am sorry, I cannot do that."
    if "NOFACTS" in text:
        return json.dumps({"answer": "none"})
    if "EMPTY" in text:
        return json.dumps({"facts": []})
    out = []
    for i, sentence in enumerate(s.strip() for s in re.split(r"(?<=[.!?])\s+", text) if s.strip()):
        fact = {"what": sentence, "when": "N/A", "where": "Bern" if i % 2 else "N/A", "who": "N/A", "why": "", "fact_type": "assistant" if i % 3 == 2 else "world",
                "fact_kind": "conversation", "entities": sorted(set(re.findall(r"\b[A-Z][a-z]{3,}\b", sentence)))}  # fmt: skip
        if "yesterday" in sentence:
            fact["fact_kind"] = "event"
        if i:
            fact["causal_relations"] = [{"target_index": i - 1, "relation_type": "caused_by"}]
        if "DRIFT" in sentence:
            fact = {"statement": sentence, "certainty": 1}
        if "BADFACT" in sentence:
            fact |= {"fact_kind": "event", "occurred_start": 20260101, "occurred_end": ["x"], "entities": {"a": 1}}
        if "SURROGATE" in sentence:
            fact["what"] += " \ud83d"
        out.append(fact)
    text = json.dumps({"facts": out})
    return f"```json\n{text}\n```" if "FENCED" in sentence else text


def usage(text):
    return len(text) // 4 + 10, len(text) // 8 + 5


def results(batch):
    """(custom id, chunk or None, error or None) of every line of a finished batch, in the provider's order."""
    out = []
    for custom_id, request in reversed(batch["requests"]):
        text = text_of(request)
        if "LOSTLINE" in text:
            continue
        out.append((custom_id, text, "the model is overloaded" if "FAILLINE" in text else None))
        if "TWICELINE" in text:
            out.append((custom_id, text, None))
        if "STRANGELINE" in text:
            out.append(("chunk_77", text, None))
    return out


class Fake(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    seen, files, batches, polls = {}, {}, {}, {}
    release = set()
    lock = threading.Lock()
    provider = "openai"

    def do_GET(self):
        self.handle_any(b"")

    def do_POST(self):
        self.handle_any(self.rfile.read(int(self.headers.get("Content-Length") or 0)) if "chunked" not in self.headers.get("Transfer-Encoding", "") else self.chunks())

    def chunks(self):
        out = b""
        while size := int(self.rfile.readline(), 16):
            out += self.rfile.read(size)
            self.rfile.readline()
        self.rfile.readline()
        return out

    def handle_any(self, raw):
        _, who, path = self.path.split("/", 2)
        path = "/" + path
        if self.command == "POST" and re.search(r"/(batches|batchInferenceJobs|\w[^/]*:batchGenerateContent)$", path.split("?")[0]):
            # as slow as a real submit: every chunk of a document looks for a stored batch before the first is stored
            time.sleep(0.5)
        with self.lock:
            status, headers, out = self.route(who, path, raw)
        if not isinstance(out, bytes):
            out = json.dumps(out).encode()
        self.send_response(status)
        for k, v in {"Content-Type": "application/json", **headers}.items():
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)

    def record(self, who, path, raw):
        kind = self.headers.get("Content-Type", "")
        body = raw.decode("utf-8", "replace")
        if kind.startswith("multipart/"):
            boundary = re.search(r'boundary="?([^";]+)', kind)[1]
            body, kind = body.replace(boundary, "BOUNDARY"), kind.replace(boundary, "BOUNDARY")
            body = re.sub(r"(Content-Type: \S+\r\n)(Content-Disposition: .*\r\n)", r"\2\1", body)  # aiohttp's order
        keep = {k.lower(): v for k, v in self.headers.items() if k.lower() not in ("host", "connection", "accept-encoding", "content-length", "content-type", "transfer-encoding")}
        base = f"http://{self.headers['Host']}/{who}"
        self.seen.setdefault(who, []).append(
            {"method": self.command, "path": path, "type": kind, "headers": keep, "body": body.replace(base, "{base}")})  # fmt: skip

    def form(self, raw):
        head = f"Content-Type: {self.headers['Content-Type']}\r\n\r\n".encode()
        parts = BytesParser(policy=HTTP).parsebytes(head + raw).iter_parts()
        return {p.get_param("name", header="content-disposition"): p.get_payload(decode=True) for p in parts}

    def add(self, who, provider, requests, prefix, extra=()):
        text = json.dumps(requests, sort_keys=True)
        id = prefix + hashlib.sha256(text.encode()).hexdigest()[:12]
        n = sum(1 for b in self.batches if b[0] == who and b[1].split("-again")[0] == id)
        id += f"-again{n}" if n else ""
        self.batches[who, id] = {"id": id, "requests": requests, "text": " ".join(text_of(r) for _, r in requests), **dict(extra)}
        return id

    def state(self, who, id, provider):
        """What a poll says: running on the first one and while a HOLD word waits."""
        batch, names = self.batches[who, id], STATES[provider]
        n = self.polls[who, id] = self.polls.get((who, id), 0) + 1
        if any((who, w) not in self.release for w in re.findall(r"HOLD\w+", batch["text"])):
            return names["run"]
        for word in ("FAILBATCH", "EXPIREBATCH", "CANCELBATCH"):
            if word in batch["text"] and word in names and "-again" not in id:
                return names[word]
        return names["run"] if n == 1 else names["done"]

    def chat(self, body):
        p, c = usage(body["text"])
        return {"id": "c", "object": "chat.completion", "created": 1, "model": "m", "choices": [{"index": 0, "finish_reason": "stop",
                "message": {"role": "assistant", "content": facts(body["text"])}}],
                "usage": {"prompt_tokens": p, "completion_tokens": c, "total_tokens": p + c, "prompt_tokens_details": {"cached_tokens": 4},
                          "completion_tokens_details": {"reasoning_tokens": 3}}}  # fmt: skip

    def lines(self, batch, line):
        return "".join(json.dumps(line(*r)) + "\n" for r in results(batch)).encode()

    def route(self, who, path, raw):
        ok, target, path = {}, path, path.split("?")[0]
        if path.endswith("/embeddings"):
            inputs = json.loads(raw)["input"]
            return 200, ok, {"object": "list", "model": "m", "usage": {"prompt_tokens": 1, "total_tokens": 1},
                             "data": [{"object": "embedding", "index": i, "embedding": vector(t)} for i, t in enumerate(inputs)]}  # fmt: skip
        self.record(who, target, raw)
        if self.command == "GET" and (b := next((b for (w, i), b in self.batches.items() if w == who and path.endswith(i) and "POLLFAIL" in b["text"]), None)) and not b.get("polled"):
            b["polled"] = True
            return 503, ok, {"error": {"message": "try again", "code": 503, "status": "UNAVAILABLE"}}
        if path.endswith("/chat/completions"):
            return 200, ok, self.chat({"text": "NOFACTS"})
        if path.endswith("/v1/messages"):
            return 200, ok, self.message("ok")
        if path.endswith(":generateContent"):
            return 200, ok, self.generated("ok")
        if path.startswith("/v1/messages/batches"):
            return self.anthropic(who, path, raw)
        if "/v1beta/" in path or path.startswith("/upload-session/"):
            return self.gemini(who, path, raw)
        if path.startswith("/v1/accounts/") or path.startswith("/signed/"):
            return self.fireworks(who, path, raw)
        return self.openai(who, path, raw)

    # --- OpenAI and Groq

    def openai(self, who, path, raw):
        ok, path = {}, path.removeprefix("/v1")
        if path == "/files":
            form = self.form(raw)
            id = "file-" + hashlib.sha256(form["file"]).hexdigest()[:10]
            self.files[who, id] = form["file"]
            return 200, ok, {"id": id, "object": "file", "bytes": len(form["file"]), "created_at": 1, "filename": "batch_input.jsonl", "purpose": "batch", "status": "processed"}
        if path == "/batches":
            lines = [json.loads(x) for x in self.files[who, json.loads(raw)["input_file_id"]].decode().split("\n")]
            if any("REFUSEBATCH" in json.dumps(x) for x in lines):
                return 400, ok, {"error": {"message": "Billing hard limit has been reached", "type": "invalid_request_error", "code": "billing_hard_limit_reached"}}
            id = self.add(who, "openai", [(x["custom_id"], x["body"]) for x in lines], "batch_")
            return 200, ok, self.job(who, id, "validating")
        if m := re.fullmatch(r"/batches/([^/]+)", path):
            if (who, m[1]) not in self.batches:
                return 404, ok, {"error": {"message": f"No batch found with id '{m[1]}'.", "type": "invalid_request_error"}}
            return 200, ok, self.job(who, m[1], self.state(who, m[1], "openai"))
        id = re.fullmatch(r"/files/out-([^/]+)/content", path)[1]
        def line(custom_id, text, error):
            if error:
                return {"id": "r", "custom_id": custom_id, "response": {"status_code": 500, "request_id": "q", "body": {"error": {"message": error, "code": None}}}, "error": None}
            return {"id": "r", "custom_id": custom_id, "response": {"status_code": 200, "request_id": "q", "body": self.chat({"text": text})}, "error": None}
        return 200, {"Content-Type": "application/octet-stream"}, self.lines(self.batches[who, id], line)

    def job(self, who, id, status):
        n = len(self.batches[who, id]["requests"])
        done = status == "completed"
        out = {"id": id, "object": "batch", "endpoint": "/v1/chat/completions", "errors": None, "input_file_id": "f", "completion_window": "24h", "status": status,
               "output_file_id": f"out-{id}" if done and ("NOOUTPUT" not in self.batches[who, id]["text"] or "-again" in id) else None, "created_at": 1, "request_counts": {"total": n, "completed": n if done else 0, "failed": 0}}  # fmt: skip
        if status == "failed":
            out["errors"] = {"object": "list", "data": [{"code": "invalid_json_line", "message": "Line 1 isn't valid.", "param": None, "line": 1}]}
        return out

    # --- Anthropic

    def message(self, text):
        p, c = usage(text)
        return {"id": "msg", "type": "message", "role": "assistant", "model": "claude", "stop_reason": "end_turn", "stop_sequence": None,
                "content": [{"type": "text", "text": text}], "usage": {"input_tokens": p, "output_tokens": c, "cache_read_input_tokens": 7, "cache_creation_input_tokens": 2}}  # fmt: skip

    def anthropic(self, who, path, raw):
        ok = {}
        if path == "/v1/messages/batches":
            requests = [(r["custom_id"], r["params"]) for r in json.loads(raw)["requests"]]
            return 200, ok, self.anthropic_job(who, self.add(who, "anthropic", requests, "msgbatch_"), "in_progress")
        id = path.split("/")[4]
        if not path.endswith("/results"):
            return 200, ok, self.anthropic_job(who, id, self.state(who, id, "anthropic"))

        def line(custom_id, text, error):
            if error == "the model is overloaded":
                return {"custom_id": custom_id, "result": {"type": "errored", "error": {"type": "error", "request_id": None, "error": {"type": "overloaded_error", "message": error}}}}
            if "EXPIRELINE" in text:
                return {"custom_id": custom_id, "result": {"type": "expired"}}
            return {"custom_id": custom_id, "result": {"type": "succeeded", "message": self.message(facts(text))}}

        return 200, {"Content-Type": "application/x-jsonl"}, self.lines(self.batches[who, id], line)

    def anthropic_job(self, who, id, status):
        n, done = len(self.batches[who, id]["requests"]), status == "ended"
        return {"id": id, "type": "message_batch", "processing_status": status, "request_counts": {"processing": 0 if done else n, "succeeded": n if done else 0, "errored": 0, "canceled": 0, "expired": 0},
                "ended_at": OLD if done else None, "created_at": OLD, "expires_at": OLD, "archived_at": None, "cancel_initiated_at": None,
                "results_url": f"http://{self.headers['Host']}/{who}/v1/messages/batches/{id}/results" if done else None}  # fmt: skip

    # --- Gemini

    def generated(self, text):
        p, c = usage(text)
        return {"candidates": [{"content": {"role": "model", "parts": [{"text": text}]}, "finishReason": "STOP"}],
                "usageMetadata": {"promptTokenCount": p, "candidatesTokenCount": c, "totalTokenCount": p + c, "thoughtsTokenCount": 3, "cachedContentTokenCount": 2}}  # fmt: skip

    def gemini(self, who, path, raw):
        ok = {}
        if path == "/upload/v1beta/files":
            return 200, {"X-Goog-Upload-URL": f"http://{self.headers['Host']}/{who}/upload-session/1", "X-Goog-Upload-Status": "active"}, {}
        if path.startswith("/upload-session/"):
            id = "files/" + hashlib.sha256(raw).hexdigest()[:10]
            self.files[who, id] = raw
            return 200, {"X-Goog-Upload-Status": "final"}, {"file": {"name": id, "mimeType": "jsonl", "sizeBytes": str(len(raw)), "state": "ACTIVE", "uri": "u"}}
        if path.endswith(":batchGenerateContent"):
            name = json.loads(raw)["batch"]["inputConfig"]["fileName"]
            lines = [json.loads(x) for x in self.files[who, name].decode().split("\n")]
            id = self.add(who, "gemini", [(x["key"], x["request"]) for x in lines], "batches/")
            return 200, ok, self.gemini_job(who, id, "JOB_STATE_PENDING")
        if m := re.fullmatch(r"/v1beta/(batches/[^/:]+)", path):
            return 200, ok, self.gemini_job(who, m[1], self.state(who, m[1], "gemini"))
        id = "batches/" + re.fullmatch(r"/(?:download/)?v1beta/files/out-([^/]+):download", path)[1]

        def line(custom_id, text, error):
            return {"key": custom_id, "error": {"code": 503, "message": error}} if error else {"key": custom_id, "response": self.generated(facts(text))}

        return 200, {"Content-Type": "application/octet-stream"}, self.lines(self.batches[who, id], line)

    def gemini_job(self, who, id, state):
        n = len(self.batches[who, id]["requests"])
        meta = {"@type": "x", "model": "models/m", "displayName": "hindsight-batch", "state": state.replace("JOB_STATE", "BATCH_STATE"), "createTime": OLD, "name": id,
                "batchStats": {"requestCount": str(n), "successfulRequestCount": str(n), "pendingRequestCount": "0"}}  # fmt: skip
        out = {"name": id, "metadata": meta}
        if state == "JOB_STATE_SUCCEEDED":
            meta["output"] = {"responsesFile": f"files/out-{id.removeprefix('batches/')}"}
            out |= {"done": True, "response": {"@type": "x", "responsesFile": f"files/out-{id.removeprefix('batches/')}"}}
        if state == "JOB_STATE_FAILED":
            out |= {"done": True, "error": {"code": 13, "message": "internal error"}}
        return out

    # --- Fireworks

    def fireworks(self, who, path, raw):
        ok = {}
        if path.endswith("/datasets"):
            return 200, ok, {}
        if m := re.search(r"/datasets/(hs-batch-in-\w+):upload$", path):
            self.files[who, m[1]] = self.form(raw)["file"]
            return 200, ok, {}
        if path.endswith("/batchInferenceJobs"):
            job = json.loads(raw)
            lines = [json.loads(x) for x in self.files[who, job["inputDatasetId"].split("/")[-1]].decode().split("\n")]
            id = self.add(who, "fireworks", [(x["custom_id"], x["body"]) for x in lines], "job-", {"out": job["outputDatasetId"]}.items())
            return 200, ok, {"name": f"accounts/acct/batchInferenceJobs/{id}", "state": "JOB_STATE_VALIDATING"}
        if m := re.search(r"/batchInferenceJobs/([^/]+)$", path):
            batch, state = self.batches[who, m[1]], self.state(who, m[1], "fireworks")
            n = len(batch["requests"])
            out = {"name": f"accounts/acct/batchInferenceJobs/{m[1]}", "state": state, "createTime": OLD if "STUCKBATCH" in batch["text"] else "2099-01-01T00:00:00Z", "outputDatasetId": batch["out"],
                   "jobProgress": {"totalInputRequests": n, "successfullyProcessedRequests": str(n), "failedRequests": 0}}  # fmt: skip
            if state == "FAILED":
                out["status"] = {"code": "INTERNAL", "message": "it broke"}
            return 200, ok, out
        if m := re.search(r"/datasets/([^/]+):getDownloadEndpoint$", path):
            id = next(b["id"] for (w, _), b in self.batches.items() if w == who and b.get("out", "").endswith(m[1]))
            base = f"http://{self.headers['Host']}/{who}/signed/{id}"
            return 200, ok, {"filenameToSignedUrls": {"results.jsonl": f"{base}/results?sig=a%2Bb%3D", "errors.jsonl": f"{base}/errors?sig=c"}}
        _, _, id, kind = path.split("/")

        def keep(r):
            return bool(r[2]) == (kind == "errors")

        def line(custom_id, text, error):
            return {"custom_id": custom_id, "error": {"message": error}} if error else {"custom_id": custom_id, "response": self.chat({"text": text})}

        out = "\n".join(json.dumps(line(*r)) for r in results(self.batches[who, id]) if keep(r))
        return 200, {"Content-Type": "application/octet-stream"}, out.encode()

    def log_message(self, *args):
        pass
