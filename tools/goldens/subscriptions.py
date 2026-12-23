"""Goldens of the providers that sign in with a subscription: testdata/llm/subscriptions/*.json.

Run: python -I tools/goldens/subscriptions.py            # write the goldens
     python -I tools/goldens/subscriptions.py --check    # regenerate, compare byte for byte

Each file is {"args": ..., "want": ...}. args are the environment, the files of the home directory ("home"), the call
and the scripted replies; every request, whatever its host, reaches one server on loopback and takes the next reply.
want is what the reference did: the requests with their real URLs, the result or error, the sleeps, the trace records
and the files of the home directory afterwards. The clock stands at NOW, the home directory is a temporary one, and
all tokens are made up.
"""

import asyncio
import base64
import contextlib
import json
import os
import pathlib
import re
import sys
import tempfile
import time
import types
from datetime import UTC, datetime

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
OUT = ROOT / "testdata" / "llm" / "subscriptions"
_HOME = tempfile.TemporaryDirectory()
os.environ["HOME"] = _HOME.name
for name in ("CODEX_HOME", "HINDSIGHT_API_LLM_CODEX_HOME", "HINDSIGHT_API_LLM_CHATGPT_HOME", "HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH"):
    os.environ.pop(name, None)

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("subscription goldens: hindsight_api is not importable; create .venv-ref first")

sys.path.insert(0, str(ROOT / "tools" / "pyoracle"))

import logging  # noqa: E402

import aiohttp  # noqa: E402
import httpx2  # noqa: E402
from oracle_fns import _hs  # noqa: E402, I001
from ns_gemini import _Module, _patched, _record, response_format  # noqa: E402
from ns_providers import _Server  # noqa: E402

NOW = 1796644800  # 2026-12-07T12:00:00Z
NOISE = re.compile(r"(host|connection|accept-encoding|content-length|x-stainless-.*|x-recorded-url): .*")


class FixedDT(datetime):
    @classmethod
    def now(cls, tz=None):
        return cls.fromtimestamp(NOW, tz or UTC)


class Upstream(_Server):
    def __init__(self, replies):
        super().__init__(replies, [])

    async def handle(self, reader, writer):
        try:
            while True:
                head = (await reader.readuntil(b"\r\n\r\n")).decode("latin-1").split("\r\n")
                headers = {k.lower(): v.strip() for k, _, v in (line.partition(":") for line in head[1:] if line)}
                body = (await reader.readexactly(int(headers.get("content-length", "0")))).decode()
                with contextlib.suppress(json.JSONDecodeError):
                    body = dict(sorted(json.loads(body).items()))
                self.requests.append({
                    "method": head[0].split(" ")[0], "url": headers["x-recorded-url"],
                    "headers": {k: v for k, v in sorted(headers.items()) if not NOISE.fullmatch(f"{k}: {v}")}, "body": body})
                r = self.replies[min(len(self.requests), len(self.replies)) - 1]
                if r.get("fail") == "timeout":
                    await reader.read()
                    return
                if r.get("fail") == "disconnect":
                    return
                if r.get("fail") == "cut":
                    writer.write(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: 100000\r\n\r\n" + r["body"].encode())
                    await writer.drain()
                    return
                self.reply(writer, r)
                await writer.drain()
        except (ConnectionError, asyncio.IncompleteReadError):
            pass
        finally:
            writer.close()


async def run(args):
    cfg_mod, lw, rr, tracing = _hs("config"), _hs("engine.llm_wrapper"), _hs("engine.remote_retry"), _hs("tracing")
    p = "engine.providers."
    impls = [_hs(p + m) for m in ("codex_llm", "xai_oauth_llm", "openai_compatible_llm", "openai_responses_llm")]
    clocks = [_hs(p + m) for m in ("codex_auth", "codex_llm", "nous_auth", "chatgpt_auth", "chatgpt_llm", "openai_compatible_llm")]
    chatgpt = _hs(p + "chatgpt_auth")
    up, sleeps, records = Upstream(args["replies"]), [], []

    async def sleep(d):
        sleeps.append(d)

    server = await asyncio.start_server(up.handle, "127.0.0.1", 0)
    port = server.sockets[0].getsockname()[1]
    aio_request, httpx_request = aiohttp.ClientSession._request, httpx2.AsyncHTTPTransport.handle_async_request

    async def aio(self, method, url, **kw):
        kw["headers"] = {**(kw.get("headers") or {}), "X-Recorded-Url": str(url)}
        return await aio_request(self, method, f"http://127.0.0.1:{port}/", **kw)

    async def httpx(self, request):
        request.headers["X-Recorded-Url"] = str(request.url)
        request.url = httpx2.URL(f"http://127.0.0.1:{port}/")
        return await httpx_request(self, request)

    half = types.SimpleNamespace(uniform=lambda lo, hi: lo + (hi - lo) * 0.5)
    recorder = types.SimpleNamespace(record_llm_call=lambda **kw: records.append(_record(kw)))
    folder = tempfile.TemporaryDirectory()
    home = pathlib.Path(folder.name)
    for name, content in args["home"].items():
        path = home / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content if isinstance(content, str) else json.dumps(content))

    def hide(text):
        return text.replace(folder.name, "{home}").replace(f"http://127.0.0.1:{port}/", up.requests[-1]["url"] if up.requests else "")

    saved_env, saved_cache = dict(os.environ), cfg_mod._config_cache
    os.environ.clear()
    os.environ.update({k: v.replace("{home}", folder.name) for k, v in args["env"].items()}, HOME=folder.name)
    chatgpt.ChatGPTAuth._shared.clear()
    llm, out = None, {"content": None, "usage": None, "error": None}
    try:
        with _patched(
            *[(m, "asyncio", _Module(asyncio, sleep=sleep)) for m in impls],
            *[(m, "datetime", FixedDT) for m in clocks if hasattr(m, "datetime")],
            (time, "time", lambda: float(NOW)),
            (aiohttp.ClientSession, "_request", aio),
            (httpx2.AsyncHTTPTransport, "handle_async_request", httpx),
            (rr, "random", half),
            (tracing, "get_span_recorder", lambda: recorder),
        ):
            try:
                cfg_mod._config_cache = cfg_mod.HindsightConfig.from_env()
                if batches := args.get("embed"):
                    emb = _hs("engine.embeddings")
                    backend = emb.create_embeddings_from_env()
                    await backend.initialize()
                    vectors = [await _hs("engine.retain.embedding_utils").generate_embeddings_batch(backend, b, "document") for b in batches]
                    out["content"] = [emb.embedding_model_id(backend), *vectors]
                    args["calls"] = 0
                else:
                    llm = lw.LLMProvider.from_env()
                for _ in range(args.get("calls", 1)):
                    if args.get("verify"):
                        await llm.verify_connection()
                        continue
                    res = await llm.call(
                        messages=args["messages"],
                        response_format=response_format(args.get("format")),
                        max_completion_tokens=args.get("max_completion_tokens"),
                        temperature=args.get("temperature"),
                        scope=args.get("scope", "memory"),
                        skip_validation=True,
                        strict_schema=args.get("strict"),
                        max_retries=args.get("max_retries", 2),
                        initial_backoff=1.0,
                        max_backoff=float(args.get("max_backoff", 60)),
                    )
                    out["content"], out["usage"] = res.content, res.usage.model_dump()
            except Exception as e:  # noqa: BLE001 - the class and text are the result
                out["error"] = {"class": type(e).__name__, "message": hide(str(e))}
                if retry_at := getattr(e, "retry_at", None):
                    out["error"]["retry_at"] = retry_at.isoformat()
    finally:
        cfg_mod._config_cache = saved_cache
        os.environ.clear()
        os.environ.update(saved_env)
        if llm is not None:
            await llm.cleanup()
        server.close()
        out.update(requests=up.requests, sleeps=[float(s) for s in sleeps], records=records, home={
            str(f.relative_to(home)): f.read_text() for f in sorted(home.rglob("*")) if f.is_file() and f.suffix != ".lock"})
        folder.cleanup()
    return out


def jwt(name, seconds):
    part = lambda v: base64.urlsafe_b64encode(json.dumps(v).encode()).rstrip(b"=").decode()  # noqa: E731
    return f"{part({'alg': 'none'})}.{part({'exp': NOW + seconds, 'sub': name})}.c2ln"


P = "HINDSIGHT_API_LLM_"
FRESH, STALE, NEW = jwt("fresh", 3600), jwt("stale", 30), jwt("new", 7200)
MESSAGES = [{"role": "system", "content": "You extract facts."}, {"role": "user", "content": "Anna moved to Munich. Вчера шёл дождь."}]
RETAIN = {"messages": MESSAGES, "format": {"kind": "retain"}, "scope": "retain_extract_facts", "temperature": 0.1, "max_completion_tokens": 64000}
FACTS = '{"facts": []}'
TURNS = [*MESSAGES, {"role": "assistant", "content": "[]"}, {"role": "user", "content": "Again."}]
IMAGE = [MESSAGES[0], {"role": "user", "content": [
    {"type": "text", "text": "look"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgo="}}]}]


def sse(*events):
    return {"headers": {"Content-Type": "text/event-stream"},
            "body": "".join(f"event: {e['type']}\ndata: {json.dumps(e, ensure_ascii=False)}\n\n" for e in events)}


USAGE = {"input_tokens": 1200, "output_tokens": 90, "total_tokens": 1290, "input_tokens_details": {"cached_tokens": 1000},
         "output_tokens_details": {"reasoning_tokens": 60}}


def message(text, **more):
    return {"type": "message", "id": "msg_1", "role": "assistant", "status": "completed",
            "content": [{"type": "output_text", "text": text, "annotations": []}], **more}


def response(*items, status="completed", **more):
    return {"id": "resp_1", "object": "response", "status": status, "output": list(items), "usage": USAGE, **more}


def refusal(status, code=None, message="it's down", headers=None, **more):
    return {"status": status, "body": {"error": {"message": message, "type": "server_error", "code": code, **more}},
            **({"headers": headers} if headers else {})}


def responses_failures(call, ok):
    """Failures that a provider on the Responses API is asked about."""
    yield "http-400", {**call, "max_retries": 1, "replies": [refusal(400), refusal(400)]}
    yield "http-500-then-ok", {**call, "replies": [refusal(500), refusal(503), ok]}
    yield "http-429-then-ok", {**call, "replies": [refusal(429), ok]}
    yield "disconnect", {**call, "replies": [{"fail": "disconnect"}, ok]}
    yield "stream-empty", {**call, "max_retries": 1, "replies": [sse(), sse()]}
    failed = lambda code: sse({"type": "response.failed", "response": response(status="failed", error={"code": code, "message": "nope"})})  # noqa: E731
    yield "stream-failed", {**call, "replies": [failed("server_error"), ok]}
    yield "stream-failed-policy", {**call, "max_retries": 1, "replies": [failed("invalid_prompt")]}
    yield "stream-error-event", {**call, "replies": [sse({"type": "error", "code": "rate_limit_exceeded", "message": "slow down", "param": None}), ok]}
    yield "stream-bare-error", {**call, "max_retries": 1, "replies": [sse({"type": "error", "error": {"code": "server_error", "message": "oops"}})]}
    cut = {"type": "response.incomplete", "response": response(message("the ans"), status="incomplete", incomplete_details={"reason": "max_output_tokens"})}
    yield "incomplete", {**call, "max_retries": 0, "replies": [sse({"type": "response.output_text.delta", "output_index": 0, "delta": "the ans"}, cut)]}
    blocked = {"type": "response.incomplete", "response": response(status="incomplete", incomplete_details={"reason": "content_filter"})}
    yield "content-filter", {**call, "replies": [sse(blocked)]}
    other = {"type": "response.incomplete", "response": response(status="incomplete", incomplete_details={"reason": "tired"})}
    yield "incomplete-other", {**call, "max_retries": 0, "replies": [sse(other)]}


def codex_reply(text="ok", **more):
    return sse({"type": "response.created", "response": response(status="in_progress")},
               *[{"type": "response.output_text.delta", "output_index": 0, "item_id": "msg_1", "delta": d} for d in (text[:3], text[3:]) if d],
               {"type": "response.output_item.done", "output_index": 0, "item": message(text, **more)},
               {"type": "response.completed", "response": response(message(text))})


def codex_store(access=FRESH, **more):
    return {".codex/auth.json": {"auth_mode": "chatgpt", "OPENAI_API_KEY": None, "tokens": {
        "id_token": "id-1", "access_token": access, "refresh_token": "refresh-1", "account_id": "acct-1", **more}, "last_refresh": "2026-12-01T00:00:00Z"}}


def codex():
    env = {P + "PROVIDER": "openai-codex"}
    call = {"env": env, "home": codex_store(), "messages": MESSAGES}
    ok, facts = codex_reply(), codex_reply(FACTS)
    yield "text", {**call, "max_completion_tokens": 100, "temperature": 0.3, "scope": "reflect", "replies": [ok]}
    yield "retain-soft", {**call, **RETAIN, "strict": False, "replies": [facts]}
    yield "retain-strict", {**call, **RETAIN, "strict": True, "replies": [facts]}
    yield "delta", {**call, "format": {"kind": "delta"}, "scope": "mental_model_delta_ops", "replies": [codex_reply('{"operations": []}')]}
    yield "no-system", {**call, "messages": MESSAGES[1:], "replies": [ok]}
    yield "two-systems", {**call, "messages": [MESSAGES[0], *TURNS], "replies": [ok]}
    yield "image", {**call, "messages": IMAGE, "replies": [ok]}
    yield "bad-json", {**call, **RETAIN, "strict": True, "replies": [codex_reply("not json"), codex_reply('```json\n{"facts": [],}\n```')]}
    yield "settings", {**call, **RETAIN, "strict": True, "replies": [facts], "env": {
        **env, P + "MODEL": "openai/gpt-6-sol", P + "REASONING_EFFORT": "low", P + "BASE_URL": "https://proxy.example/backend/",
        P + "EXTRA_BODY": '{"reasoning": {"summary": "auto"}, "text": {"verbosity": "low"}, "prompt_cache_key": "mine", "service_tier": "flex"}'}}
    yield "base-url-v1", {**call, "env": {**env, P + "BASE_URL": "https://api.openai.com/v1"}, "replies": [ok]}
    yield "home-setting", {"env": {**env, P + "CODEX_HOME": "{home}/other"}, "messages": MESSAGES, "replies": [ok],
                           "home": {"other/auth.json": codex_store()[".codex/auth.json"]}}
    yield "home-variable", {"env": {**env, "CODEX_HOME": "{home}/other"}, "messages": MESSAGES, "replies": [ok],
                            "home": {"other/auth.json": codex_store()[".codex/auth.json"]}}
    yield "two-messages", {**call, "replies": [sse(
        {"type": "response.output_text.delta", "output_index": 0, "delta": "Let me think"},
        {"type": "response.output_item.done", "output_index": 0, "item": message("Let me think", phase="commentary")},
        {"type": "response.output_text.delta", "output_index": 1, "delta": "the answer"},
        {"type": "response.output_item.done", "output_index": 1, "item": message("the answer", phase="final_answer")},
        {"type": "response.completed", "response": response()})]}
    yield "no-usage", {**call, "replies": [sse({"type": "response.output_text.delta", "output_index": 0, "delta": "x" * 41})]}
    for name, args in responses_failures(call, ok):
        yield name, args
    limit = lambda at: {"status": 429, "body": {"error": {"type": "usage_limit_reached", "message": "limit", "resets_at": at}}}  # noqa: E731
    yield "quota-far", {**call, "replies": [limit(NOW + 7200)]}
    yield "quota-near", {**call, "replies": [limit(NOW + 20), ok]}
    yield "quota-invalid", {**call, "replies": [limit("soon"), limit(True), limit(-5)]}
    yield "verify", {**call, "verify": True, "replies": [ok]}
    yield "verify-quota", {**call, "verify": True, "replies": [limit(NOW + 7200)]}
    yield "verify-400", {**call, "verify": True, "replies": [refusal(400)]}

    token = {"body": {"access_token": NEW, "refresh_token": "refresh-2", "id_token": "id-2"}}
    stale = {**call, "home": codex_store(STALE)}
    yield "refresh-proactive", {**stale, "calls": 2, "replies": [token, ok, ok]}
    yield "refresh-keeps-token", {**stale, "replies": [{"body": {"access_token": NEW}}, ok]}
    yield "refresh-reused", {**stale, "replies": [{"status": 401, "body": {"error": {"code": "refresh_token_reused"}}}]}
    yield "refresh-401", {**stale, "replies": [{"status": 401, "body": "no"}]}
    yield "refresh-500", {**stale, "replies": [{"status": 500, "body": "no"}]}
    yield "refresh-not-json", {**stale, "replies": [{"body": "[broken"}]}
    yield "refresh-empty", {**stale, "replies": [{"body": {}}]}
    yield "refresh-disconnect", {**stale, "replies": [{"fail": "disconnect"}]}
    yield "refresh-none", {**call, "home": codex_store(STALE, refresh_token=""), "replies": [ok]}
    yield "http-401", {**call, "replies": [refusal(401), token, ok]}
    yield "http-403", {**call, "replies": [refusal(403), token, ok]}
    yield "http-401-twice", {**call, "replies": [refusal(401), token, refusal(401)]}
    yield "http-401-expired", {**call, "replies": [refusal(401), {"status": 401, "body": {"error": {"code": "refresh_token_expired"}}}]}
    yield "http-401-refresh-500", {**call, "replies": [refusal(401), {"status": 500, "body": ""}]}
    for name, home in {"none": {}, "api-key": {".codex/auth.json": {"auth_mode": "apikey"}}, "empty": {".codex/auth.json": {"auth_mode": "chatgpt", "tokens": {}}},
                       "broken": {".codex/auth.json": "{nope"}}.items():
        yield f"login-{name}", {**call, "home": home, "replies": [ok]}


def chat(text="ok", finish="stop", **more):
    return {"body": {"id": "c1", "object": "chat.completion", "created": 1, "model": "m", "choices": [
        {"index": 0, "message": {"role": "assistant", "content": text}, "finish_reason": finish}],
        "usage": {"prompt_tokens": 90, "completion_tokens": 36, "total_tokens": 126, "prompt_tokens_details": {"cached_tokens": 64},
                  "completion_tokens_details": {"reasoning_tokens": 25}}, **more}}


def nous_store(access=FRESH, **more):
    return {".hermes/auth.json": {"version": 1, "active_provider": "nous", "providers": {
        "nous": {"access_token": access, "refresh_token": "refresh-1", "client_id": "hermes-cli", "scope": "inference", **more},
        "other": {"key": "kept"}}, "updated_at": "2026-12-01T00:00:00Z"}}


def nous():
    env = {P + "PROVIDER": "nous"}
    call = {"env": env, "home": nous_store(), "messages": MESSAGES}
    ok, facts = chat(), chat(FACTS)
    yield "text", {**call, "max_completion_tokens": 100, "temperature": 0.3, "scope": "reflect", "replies": [ok]}
    yield "retain-soft", {**call, **RETAIN, "strict": False, "replies": [facts]}
    yield "retain-strict", {**call, **RETAIN, "strict": True, "replies": [facts]}
    yield "store-url", {**call, "home": nous_store(inference_base_url="https://other.example/v1/"), "replies": [ok]}
    yield "settings", {**call, "replies": [ok], "env": {
        **env, P + "MODEL": "hermes-5", P + "REASONING_EFFORT": "low", P + "BASE_URL": "https://proxy.example/v1", P + "EXTRA_BODY": '{"top_k": 5}',
        P + "DEFAULT_HEADERS": '{"X-Team": "memory"}', P + "CACHE_AFFINITY": "openai_prompt_cache_key"}}
    yield "http-500-then-ok", {**call, "replies": [refusal(500), ok]}
    yield "http-400", {**call, "max_retries": 0, "replies": [refusal(400)]}
    yield "verify", {**call, "verify": True, "replies": [ok]}
    yield "verify-401", {**call, "verify": True, "replies": [refusal(401), {"status": 401, "body": {"error": "invalid_grant"}}]}
    token = {"body": {"access_token": NEW, "refresh_token": "refresh-2", "expires_in": 7200, "token_type": "Bearer"}}
    stale = {**call, "home": nous_store(jwt("stale", 100))}
    yield "refresh-proactive", {**stale, "calls": 2, "replies": [token, ok, ok]}
    yield "refresh-portal-url", {**call, "home": nous_store(STALE, portal_base_url="https://portal.example/", client_id="other-client"),
                                 "replies": [{"body": {"access_token": NEW}}, ok]}
    yield "refresh-invalid", {**stale, "replies": [{"status": 400, "body": {"error": "invalid_grant"}}]}
    yield "refresh-401", {**stale, "replies": [{"status": 401, "body": "no"}]}
    yield "refresh-503", {**stale, "replies": [{"status": 503, "body": "no"}]}
    yield "refresh-not-json", {**stale, "replies": [{"body": "[broken"}]}
    yield "refresh-empty", {**stale, "replies": [{"body": {}}]}
    yield "refresh-none", {**call, "home": nous_store(STALE, refresh_token=""), "replies": [ok]}
    yield "http-401", {**call, "replies": [refusal(401), token, ok]}
    yield "http-401-twice", {**call, "replies": [refusal(401), token, refusal(401)]}
    yield "http-401-expired", {**call, "replies": [refusal(401), {"status": 401, "body": {"error": "refresh_token_reused"}}]}
    for name, home in {"none": {}, "other": {".hermes/auth.json": {"providers": {}}}, "empty": {".hermes/auth.json": {"providers": {"nous": {"a": 1}}}},
                       "broken": {".hermes/auth.json": "{nope"}}.items():
        yield f"login-{name}", {**call, "home": home, "replies": [ok]}


def xai_store(access="xai-1", expires_at=NOW + 3600, **more):
    return {".hindsight/xai_oauth.json": {"auth_mode": "xai-oauth-device-code", "tokens": {"access_token": access, "refresh_token": "refresh-1"},
                                          "expires_at": expires_at, "obtained_at": NOW - 3000.0, "scope": "api:access",
                                          "token_endpoint": "https://auth.x.ai/oauth2/token", **more}}


def xai():
    env = {P + "PROVIDER": "xai-oauth"}
    call = {"env": env, "home": xai_store(), "messages": MESSAGES}
    ok, facts = chat(), chat(FACTS)
    yield "text", {**call, "max_completion_tokens": 100, "temperature": 0.3, "scope": "reflect", "replies": [ok]}
    yield "retain-soft", {**call, **RETAIN, "strict": False, "replies": [facts]}
    yield "retain-strict", {**call, **RETAIN, "strict": True, "replies": [facts]}
    yield "image-soft", {**call, **RETAIN, "messages": IMAGE, "strict": False, "replies": [facts]}
    yield "image-first-soft", {**call, **RETAIN, "messages": IMAGE[1:], "strict": False, "replies": [facts]}
    yield "settings", {**call, "replies": [ok], "home": {"store.json": xai_store()[".hindsight/xai_oauth.json"]}, "env": {
        **env, P + "MODEL": "grok-5", P + "REASONING_EFFORT": "high", P + "BASE_URL": "https://ignored.example/v1",
        "HINDSIGHT_API_XAI_OAUTH_BASE_URL": "https://Proxy.example/v1/", "HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH": "{home}/store.json"}}
    yield "effort-none", {**call, "env": {**env, P + "REASONING_EFFORT": " None ", P + "BASE_URL": "https://proxy.example/v1"}, "replies": [ok]}
    yield "bad-json", {**call, **RETAIN, "replies": [chat("not json"), chat('```json\n{"facts": [],}\n```')]}
    yield "length-json", {**call, **RETAIN, "max_retries": 0, "replies": [chat('{"facts": [', "length")]}
    yield "no-usage", {**call, "replies": [{"body": {"choices": [{"message": {"content": "ok"}}]}}]}
    yield "plain-usage", {**call, "replies": [chat(usage={"prompt_tokens": 9, "completion_tokens": 3, "total_tokens": 12})]}
    yield "no-choices", {**call, "max_retries": 1, "replies": [{"body": {"choices": []}}]}
    yield "empty", {**call, "max_retries": 1, "replies": [chat("")]}
    yield "null-content", {**call, "max_retries": 0, "replies": [chat(None, None)]}
    yield "content-filter", {**call, "replies": [chat("", "content_filter")]}
    yield "not-json", {**call, "max_retries": 1, "replies": [{"body": "<html>é</html>"}]}
    yield "wrong-types", {**call, "max_retries": 0, "replies": [{"body": {"choices": [{"message": {"content": 5}}]}}]}
    yield "http-400", {**call, "replies": [refusal(400, "bad_thing")]}
    yield "http-400-text", {**call, "replies": [{"status": 400, "body": "prompt: secret"}]}
    yield "http-400-string", {**call, "replies": [{"status": 400, "body": {"code": "c1", "error": "a" * 300}}]}
    yield "http-404-odd", {**call, "replies": [{"status": 404, "body": {"detail": "x"}}]}
    yield "http-500-then-ok", {**call, "replies": [refusal(500), {"status": 408, "body": ""}, ok]}
    yield "http-429-then-ok", {**call, "replies": [refusal(429, headers={"Retry-After": "7"}), refusal(429, headers={"Retry-After": "x"}), ok]}
    yield "http-429-exhausted", {**call, "max_retries": 1, "max_backoff": 5, "replies": [refusal(429, headers={"Retry-After": "7200"})]}
    yield "disconnect", {**call, "replies": [{"fail": "disconnect"}, ok]}
    yield "disconnect-exhausted", {**call, "max_retries": 0, "replies": [{"fail": "disconnect"}]}
    yield "http-403-limit", {**call, "replies": [{"status": 403, "body": {"code": "personal-team-blocked:spending-limit", "error": "x"}}]}
    yield "http-403-tier", {**call, "replies": [{"status": 403, "body": "no"}]}
    yield "http-403-code", {**call, "replies": [refusal(403, "blocked")]}
    yield "verify", {**call, "verify": True, "replies": [ok]}
    yield "verify-limit", {**call, "verify": True, "replies": [{"status": 403, "body": {"code": "personal-team-blocked:spending-limit"}}]}
    yield "verify-429", {**call, "verify": True, "replies": [refusal(429)]}
    yield "verify-429-bytes", {**call, "verify": True, "replies": [{"status": 400, "body": "x" * 429}]}
    token = {"body": {"access_token": "xai-2", "refresh_token": "refresh-2", "expires_in": 21600, "scope": "api:access more"}}
    stale = {**call, "home": xai_store(expires_at=NOW + 90)}
    yield "refresh-proactive", {**stale, "calls": 2, "replies": [token, ok, ok]}
    yield "refresh-discovery", {**call, "home": xai_store(expires_at="soon", token_endpoint=""), "replies": [
        {"body": {"token_endpoint": "https://auth.x.ai/oauth2/token", "device_authorization_endpoint": "https://auth.x.ai/oauth2/device/code"}},
        {"body": {"access_token": "xai-2"}}, ok]}
    yield "refresh-off-origin", {**call, "home": xai_store(expires_at=None, token_endpoint="https://x.ai.example/token"), "replies": [ok]}
    yield "refresh-gap", {**call, "home": xai_store(expires_at=NOW + 5, obtained_at=NOW - 10), "max_retries": 1, "replies": [ok]}
    yield "refresh-500-then-ok", {**stale, "replies": [{"status": 500, "body": "no"}, token, ok]}
    yield "refresh-403", {**stale, "max_retries": 0, "replies": [{"status": 403, "body": "no"}]}
    yield "refresh-not-json", {**stale, "max_retries": 0, "replies": [{"body": "[broken"}]}
    yield "refresh-empty", {**stale, "max_retries": 0, "replies": [{"body": {}}]}
    yield "refresh-rejected-once", {**stale, "replies": [{"status": 400, "body": {"error": "invalid_grant"}}, token, ok]}
    yield "refresh-rejected", {**stale, "calls": 1, "replies": [{"status": 400, "body": {"error": "invalid_grant"}}]}
    yield "http-401", {**call, "replies": [refusal(401), token, ok]}
    yield "http-401-twice", {**call, "replies": [refusal(401), token, refusal(401)]}
    for name, home in {"none": {}, "empty": {".hindsight/xai_oauth.json": {"tokens": {}}}, "broken": {".hindsight/xai_oauth.json": "{nope"}}.items():
        yield f"login-{name}", {**call, "home": home, "replies": [ok]}


SCOPES = ["chatgpt.tokens.use.direct", "email", "openid"]


def chatgpt_store(access=FRESH, **more):
    return {".hindsight/chatgpt/credentials.json": {
        "email": "a@example.com", "issuer": "https://auth.openai.com", "subject": "user-1", "client_id": "client-1", "ext_agent_host_id": "urn:uuid:1",
        "id_token": "id-1", "access_token": access, "refresh_token": "refresh-1", "token_type": "Bearer", "expires_in": 3600, "scopes": SCOPES,
        "saved_at": "2026-12-07T11:00:00Z", **more}}


def chatgpt():
    env = {P + "PROVIDER": "chatgpt"}
    call = {"env": env, "home": chatgpt_store(), "messages": MESSAGES}

    def answer(*items, **more):
        items = [message(i) if isinstance(i, str) else i for i in items]
        return sse({"type": "response.created", "response": response(status="in_progress")},
                   *[{"type": "response.output_item.done", "output_index": n, "item": i} for n, i in enumerate(items)],
                   {"type": "response.completed", "response": response(*items, **more)})

    ok, facts = answer("ok"), answer(FACTS)
    yield "text", {**call, "max_completion_tokens": 100, "temperature": 0.3, "scope": "reflect", "replies": [ok]}
    yield "retain-soft", {**call, **RETAIN, "strict": False, "replies": [facts]}
    yield "retain-strict", {**call, **RETAIN, "strict": True, "replies": [facts]}
    yield "image", {**call, "messages": IMAGE, "replies": [ok]}
    yield "bad-json", {**call, **RETAIN, "replies": [answer("not json"), answer('```json\n{"facts": [],}\n```')]}
    yield "settings", {**call, **RETAIN, "strict": True, "replies": [facts], "env": {
        **env, P + "MODEL": "openai/gpt-7", P + "REASONING_EFFORT": "low", P + "BASE_URL": "https://ignored.example/v1", P + "OPENAI_SERVICE_TIER": "flex",
        P + "CACHE_AFFINITY": "auto", P + "DEFAULT_HEADERS": '{"X-Team": "memory"}', "OPENAI_ORG_ID": "org-1", "OPENAI_PROJECT_ID": "proj-1",
        P + "EXTRA_BODY": '{"text": {"verbosity": "low"}, "top_p": 0.5, "store": true, "stream": false, "metadata": {"a": "b"}, "include": ["x"]}'}}
    yield "home-setting", {"env": {**env, P + "CHATGPT_HOME": "{home}/other"}, "messages": MESSAGES, "replies": [ok],
                           "home": {"other/credentials.json": chatgpt_store()[".hindsight/chatgpt/credentials.json"]}}
    yield "phases", {**call, "replies": [answer(message("Let me think", phase="commentary"), message("the answer", phase="final_answer"))]}
    bare = sse({"type": "response.output_item.done", "output_index": 0, "item": message("ok")}, {"type": "response.completed", "response": response()})
    yield "items-only", {**call, "replies": [bare]}
    yield "crlf", {**call, "replies": [{**ok, "body": ": ping\r\n\r\n" + ok["body"].replace("\n", "\r\n")}]}
    yield "done-marker", {**call, "max_retries": 0, "replies": [{**ok, "body": "data: [DONE]\n\n" + ok["body"]}]}
    yield "broken-event", {**call, "max_retries": 1, "replies": [{**ok, "body": "data: {nope\n\n"}]}
    yield "cut-stream", {**call, "replies": [{"fail": "cut", "body": ok["body"][:200]}, ok]}
    for name, args in responses_failures(call, ok):
        yield name, args
    limit, capability = "subscription_sharing_usage_limit_exceeded", "subscription_sharing_unsupported_capability"
    failed = lambda code, **more: sse({"type": "response.failed", "response": response(status="failed", error={"code": code, "message": "nope", **more})})  # noqa: E731
    yield "limit-429", {**call, "replies": [refusal(429, limit)]}
    yield "limit-429-later", {**call, "replies": [refusal(429, limit, headers={"Retry-After": "7200"})]}
    yield "limit-429-sooner", {**call, "replies": [refusal(429, limit, headers={"Retry-After": "60"})]}
    yield "limit-stream", {**call, "replies": [failed(limit)]}
    yield "far-429", {**call, "replies": [refusal(429, "rate_limit_exceeded", headers={"Retry-After": "7200"})]}
    yield "capability-400", {**call, "replies": [refusal(400, capability, param="tools")]}
    yield "capability-stream", {**call, "replies": [failed(capability)]}
    yield "refused-403", {**call, "replies": [refusal(403, "subscription_sharing_user_not_eligible")]}
    yield "refused-401", {**call, "replies": [refusal(401, "chatpass_v2_scope_not_authorized")]}
    yield "unknown-401", {**call, "replies": [refusal(401, "subscription_sharing_new_code")]}
    yield "unavailable-stream", {**call, "replies": [failed("subscription_sharing_usage_unavailable"), ok]}
    yield "verify", {**call, "verify": True, "replies": [ok]}
    yield "verify-400", {**call, "verify": True, "replies": [refusal(400)]}
    token = {"body": {"access_token": NEW, "refresh_token": "refresh-2", "expires_in": 3600, "token_type": "Bearer", "scope": " ".join(reversed(SCOPES)), "id_token": "id-2"}}
    stale = {**call, "home": chatgpt_store(jwt("stale", 200))}
    yield "refresh-proactive", {**stale, "calls": 2, "replies": [token, ok, ok]}
    yield "refresh-opaque", {**call, "home": chatgpt_store("opaque", expires_in=3700), "replies": [{"body": {"access_token": "opaque-2", "expires_in": "7200"}}, ok]}
    yield "refresh-not-before", {**call, "home": chatgpt_store(jwt("stale", 200), earliest_refresh_at=NOW + 100), "replies": [ok]}
    yield "refresh-odd-fields", {**stale, "replies": [{"body": {"access_token": NEW, "refresh_token": 5, "expires_in": [], "scope": None}}, ok]}
    yield "refresh-without-scope", {**stale, "replies": [{"body": {"access_token": NEW, "refresh_token": "refresh-2", "scope": "email"}}]}
    for code in ("invalid_grant", "invalid_client"):
        yield f"refresh-{code}", {**stale, "replies": [{"status": 400, "body": {"error": code}}]}
    yield "refresh-500-then-ok", {**stale, "replies": [{"status": 500, "body": "no"}, token, ok]}
    yield "refresh-disconnect", {**stale, "max_retries": 0, "replies": [{"fail": "disconnect"}]}
    yield "refresh-redirect", {**stale, "max_retries": 0, "replies": [{"status": 307, "headers": {"Location": "https://evil.example/"}, "body": ""}]}
    yield "http-401", {**call, "replies": [refusal(401), token, ok]}
    yield "http-401-twice", {**call, "replies": [refusal(401), token, refusal(401)]}
    for name, home in {"none": {}, "cleared": chatgpt_store(None, refresh_token=None, last_auth_error="token_expired"), "declined": chatgpt_store(scopes=["email"]),
                       "broken": {".hindsight/chatgpt/credentials.json": "{nope"}, "odd": chatgpt_store(email=5)}.items():
        yield f"login-{name}", {**call, "home": home, "replies": [ok]}


def embeddings():
    base = {P + "PROVIDER": "none", "HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai-codex"}
    env = {**base, "HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS": "2"}
    own = {**base, "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL": "own-model", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BATCH_SIZE": "2"}
    data = lambda n: [{"object": "embedding", "index": i, "embedding": base64.b64encode(b"\0\0\x80\x3f\0\0\0\x40").decode()} for i in range(n)]  # noqa: E731
    vectors = lambda n: {"body": {"object": "list", "data": data(n), "model": "m", "usage": {"prompt_tokens": 3, "total_tokens": 3}}}  # noqa: E731
    call = {"env": env, "home": codex_store(), "embed": [["one", "two"]]}
    token = {"body": {"access_token": NEW, "refresh_token": "refresh-2"}}
    yield "text", {**call, "replies": [vectors(2)]}
    yield "settings", {**call, "replies": [vectors(2)], "env": {
        **env, "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY": "unused", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL": "https://unused.example/v1",
        "HINDSIGHT_API_EMBEDDINGS_OPENAI_EXTRA_BODY": '{"unused": true}',
        "HINDSIGHT_API_EMBEDDINGS_PASSAGE_PREFIX": "passage: "}}
    yield "own-model", {**call, "env": own, "embed": [["one", "two"], ["three"]], "replies": [vectors(1), vectors(2), vectors(1)]}
    yield "refresh-proactive", {**call, "home": codex_store(STALE), "replies": [token, vectors(2)]}
    yield "refresh-own-model", {**call, "env": own, "home": codex_store(STALE), "replies": [vectors(1), token, vectors(2)]}
    yield "refresh-reused", {**call, "home": codex_store(STALE), "replies": [{"status": 401, "body": {"error": {"code": "refresh_token_reused"}}}]}
    yield "http-401", {**call, "replies": [refusal(401), token, vectors(2)]}
    yield "http-401-twice", {**call, "replies": [refusal(401), token, refusal(401)]}
    yield "http-400", {**call, "replies": [refusal(400)]}
    yield "login-none", {**call, "home": {}, "replies": [vectors(2)]}


def main():
    logging.disable(logging.CRITICAL)
    check = sys.argv[1:] == ["--check"]
    want = {}
    for prefix, cases in {"codex": codex, "nous": nous, "xai": xai, "chatgpt": chatgpt, "embeddings": embeddings}.items():
        for name, args in cases():
            report = asyncio.run(run(json.loads(json.dumps(args))))
            want[f"{prefix}-{name}.json"] = json.dumps({"args": args, "want": report}, ensure_ascii=False, indent=1) + "\n"
    if not check:
        OUT.mkdir(parents=True, exist_ok=True)
        for old in OUT.glob("*.json"):
            old.unlink()
        for name, text in want.items():
            (OUT / name).write_text(text, encoding="utf-8")
        print(f"{len(want)} goldens in {OUT.relative_to(ROOT)}")
        return 0
    have = {p.name: p.read_text(encoding="utf-8") for p in OUT.glob("*.json")}
    bad = sorted(n for n in want.keys() | have.keys() if want.get(n) != have.get(n))
    for n in bad:
        print(f"differs: {n}")
    print(f"{len(want)} goldens, {len(bad)} differ")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
