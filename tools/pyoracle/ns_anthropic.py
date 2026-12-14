"""anthropic.* oracle functions for internal/llm/anthropic (plan phase 2, P2.13).

anthropic.call runs the real AnthropicLLM.call against a scripted upstream, as openaicompat.call does: the
SDK's HTTP send is replaced, backoff sleeps are recorded instead of slept, the jitter draw is pinned to 0.5.
"""

import asyncio
import json
import types

from oracle_fns import OracleArgError, _arg, _hs, fn


class _Format:
    """A response format without a schema (no model_json_schema), validated by the caller."""


def _message(r):
    blocks = r["blocks"] if "blocks" in r else [{"type": "text", "text": r.get("content", "")}]
    return json.dumps({
        "id": "msg_1", "type": "message", "role": "assistant", "model": "m", "content": blocks,
        "stop_reason": r.get("stop", "end_turn"), "stop_sequence": None,
        "usage": r.get("usage", {"input_tokens": 7, "output_tokens": 3}),
    })


def _usage(u):
    return None if u is None else [u.input_tokens, u.output_tokens, u.cached_tokens]


def _response_format(a):
    schema = _arg(a, "schema", dict, None)
    if schema is not None:
        tvs = _hs("engine.providers.tools_via_schema")
        return tvs.schema_format(tvs.ResponseSchema(name="held", schema=schema))
    return _Format if _arg(a, "response_format", bool, False) else None


async def _run(a):
    import httpx2

    al = _hs("engine.providers.anthropic_llm")
    rr = _hs("engine.remote_retry")
    trace = _hs("engine.llm_trace")
    tracing = _hs("tracing")
    replies = _arg(a, "replies", list)
    if not replies:
        raise OracleArgError("replies must not be empty")
    requests, headers_seen, sleeps, spans = [], [], [], []

    async def send(self, request, **kwargs):
        requests.append(json.loads(request.content))
        headers_seen.append({k: v for k, v in request.headers.items() if k in ("authorization", "x-extra", "anthropic-version")})
        r = replies[min(len(requests) - 1, len(replies) - 1)]
        fail = r.get("fail")
        if fail == "timeout":
            await asyncio.Event().wait()
        if fail == "read_timeout":
            raise httpx2.ReadTimeout("", request=request)
        if fail == "conn":
            raise httpx2.ConnectError("connection refused", request=request)
        status = r.get("status", 0)
        body = r.get("body") if status else _message(r)
        headers = {"content-type": "application/json", **r.get("headers", {})}
        return httpx2.Response(status or 200, headers=headers, content=(body or "").encode(), request=request)

    async def fake_sleep(d):
        sleeps.append(d)

    async def wait_for(coro, timeout):
        hangs = replies[min(len(requests), len(replies) - 1)].get("fail") == "timeout"
        return await asyncio.wait_for(coro, 0.5 if hangs else None)

    def record_llm_call(**kw):
        err = kw.get("error")
        spans.append({
            "scope": kw["scope"], "messages": kw["messages"], "response": kw.get("response_content"),
            "tokens": [kw["input_tokens"], kw["output_tokens"], kw.get("cached_tokens", 0)],
            "finish_reason": kw.get("finish_reason"), "error": type(err).__name__ if err is not None else None,
        })

    saved = (httpx2.AsyncClient.send, al.asyncio, rr.random, tracing.get_span_recorder)
    httpx2.AsyncClient.send = send
    al.asyncio = types.SimpleNamespace(sleep=fake_sleep, wait_for=wait_for)
    rr.random = types.SimpleNamespace(uniform=lambda lo, hi: lo + (hi - lo) * 0.5)
    tracing.get_span_recorder = lambda: types.SimpleNamespace(record_llm_call=record_llm_call)
    try:
        llm = al.AnthropicLLM(
            provider="anthropic",
            api_key="k",
            base_url=_arg(a, "base_url", str, ""),
            model=_arg(a, "model", str),
            timeout=120.0,
            extra_body=_arg(a, "extra_body", dict, None),
            default_headers=_arg(a, "default_headers", dict, None),
        )
        results = []
        for _ in range(_arg(a, "calls", int, 1)):
            token = trace.set_response_usage(None)
            out = {"content": None, "usage": None, "error": None}
            try:
                res = await llm.call(
                    messages=_arg(a, "messages", list),
                    response_format=_response_format(a),
                    max_completion_tokens=_arg(a, "max_completion_tokens", int, None),
                    temperature=_arg(a, "temperature", (int, float), None),
                    scope=_arg(a, "scope", str, "memory"),
                    max_retries=_arg(a, "max_retries", int),
                    initial_backoff=1.0,
                    max_backoff=float(_arg(a, "max_backoff", (int, float), 60.0)),
                    skip_validation=True,
                    strict_schema=_arg(a, "strict", bool, False),
                )
                out["content"] = res.content
                out["usage"] = res.usage.model_dump()
            except Exception as e:  # noqa: BLE001 - the class and text are the result
                out["error"] = {"class": type(e).__name__, "message": str(e)}
                out["stash"] = _usage(trace.current_response_usage()) or [0, 0, 0]
            finally:
                trace.reset_response_usage(token)
            results.append(out)
        return {"results": results, "requests": requests, "headers": headers_seen, "sleeps": sleeps, "spans": spans}
    finally:
        httpx2.AsyncClient.send, al.asyncio, rr.random, tracing.get_span_recorder = saved


@fn("anthropic.call")
def _call(a):
    """AnthropicLLM(model, base_url, extra_body, default_headers).call(messages, response_format=<held schema>
    if schema, <schemaless format> if response_format, max_completion_tokens, temperature, scope, max_retries,
    max_backoff, strict_schema=strict, skip_validation=True), "calls" times on one instance, against the
    scripted "replies". Returns per call the content and usage or the error's class and str() with the stashed
    usage, and over all calls the request bodies, some headers, the backoff sleeps and the recorded spans."""
    return asyncio.run(_run(a))


@fn("anthropic.native_schema")
def _native_schema(a):
    return _hs("engine.providers.anthropic_llm")._for_native_output(_arg(a, "schema", dict))


@fn("anthropic.error_class")
def _error_class(a):
    """Class name and str() the SDK raises for an error answer with "status" and "body"."""
    import anthropic
    import httpx2

    client = anthropic.Anthropic(api_key="k")
    resp = httpx2.Response(_arg(a, "status", int), content=_arg(a, "body", str).encode(),
                           request=httpx2.Request("POST", "http://x/v1/messages"))
    e = client._make_status_error_from_response(resp)
    return {"class": type(e).__name__, "message": str(e)}


def seeds():
    out = []

    def add(name, args, expect="ok"):
        out.append((name, args, expect))

    base = {"model": "claude-haiku-5-5", "messages": [{"role": "system", "content": "s"}, {"role": "user", "content": "hi"}],
            "max_retries": 2}
    add("anthropic.call", {**base, "replies": [{"content": "ok"}]})
    add("anthropic.call", {**base, "schema": {"type": "object", "properties": {"a": {"type": "string", "maxLength": 3}}},
                           "strict": True, "calls": 2, "replies": [
                               {"status": 400, "body": "{\"type\": \"error\", \"error\": {\"message\": \"output_config: extra\"}}"},
                               {"content": "{\"a\": 1}"}]})
    add("anthropic.call", {**base, "replies": [{"fail": "conn"}, {"content": "ok"}]})
    add("anthropic.call", {**base, "replies": []}, "OracleArgError")
    add("anthropic.native_schema", {"schema": {"type": "array", "minItems": 2, "maxItems": 3}})
    add("anthropic.error_class", {"status": 529, "body": "{}"})
    return out
