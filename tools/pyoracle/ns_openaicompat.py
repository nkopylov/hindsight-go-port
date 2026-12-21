"""openaicompat.* oracle functions for internal/llm/openaicompat (plan phase 2, P2.9).

openaicompat.call runs the real OpenAICompatibleLLM.call against a scripted upstream: the
SDK's HTTP send is replaced, so each attempt takes the next scripted reply (a chat completion,
an HTTP error, a hung request or a refused connection). Backoff sleeps are recorded instead of
slept, the jitter draw is pinned to 0.5 (factor 1.0) and datetime.now is pinned. The wall-clock
cap applies only to an attempt scripted to hang (0.5 s), so a loaded host cannot time out the others.
"""

import asyncio
import json
import types
from datetime import UTC, datetime

from oracle_fns import OracleArgError, _arg, _hs, fn

_NOW = datetime(2026, 12, 7, 12, 0, 0, tzinfo=UTC)


class _Format:
    """A response format without a schema (no model_json_schema), validated by the caller."""


def _opt_float(a, key, default=None):
    v = _arg(a, key, (int, float), None)
    return default if v is None else float(v)


def _completion(r):
    msg = {"role": "assistant", "content": r.get("content")}
    finish = r.get("finish", "stop")
    choice = {"index": 0, "message": msg, "finish_reason": None if finish == "-" else finish}
    usage = r.get("usage", {"prompt_tokens": 7, "completion_tokens": 3, "total_tokens": 10})
    return json.dumps({"choices": [choice], "usage": usage})


async def _run(a):
    import httpx2

    ocl = _hs("engine.providers.openai_compatible_llm")
    rr = _hs("engine.remote_retry")
    replies = _arg(a, "replies", list)
    if not replies:
        raise OracleArgError("replies must not be empty")
    requests, sleeps = [], []

    async def send(self, request, **kwargs):
        raw = request.content
        requests.append(json.loads(raw) if raw else None)
        r = replies[min(len(requests) - 1, len(replies) - 1)]
        fail = r.get("fail")
        if fail == "timeout":
            await asyncio.Event().wait()
        if fail == "conn":
            raise httpx2.ConnectError("connection refused", request=request)
        status = r.get("status", 0)
        body = r.get("body") if status else _completion(r)
        headers = {"content-type": "application/json", **r.get("headers", {})}
        return httpx2.Response(status or 200, headers=headers, content=(body or "").encode(), request=request)

    async def fake_sleep(d):
        sleeps.append(d)

    async def wait_for(coro, timeout):
        hangs = replies[min(len(requests), len(replies) - 1)].get("fail") == "timeout"
        return await asyncio.wait_for(coro, 0.5 if hangs else None)

    class _FixedDT(datetime):
        @classmethod
        def now(cls, tz=None):
            return _NOW if tz is not None else _NOW.replace(tzinfo=None)

    saved = (httpx2.AsyncClient.send, ocl.asyncio, ocl.datetime, rr.random)
    httpx2.AsyncClient.send = send
    ocl.asyncio = types.SimpleNamespace(sleep=fake_sleep, wait_for=wait_for)
    ocl.datetime = _FixedDT
    rr.random = types.SimpleNamespace(uniform=lambda lo, hi: lo + (hi - lo) * 0.5)
    try:
        llm = ocl.OpenAICompatibleLLM(
            provider=_arg(a, "provider", str),
            api_key="k",
            base_url=_arg(a, "base_url", str, ""),
            model=_arg(a, "model", str),
            reasoning_effort=_arg(a, "reasoning_effort", str, None),
            timeout=120.0,
            groq_service_tier=_arg(a, "groq_service_tier", str, None),
            extra_body=_arg(a, "extra_body", dict, None),
        )
        out = {"content": None, "error": None}
        try:
            res = await llm.call(
                messages=_arg(a, "messages", list),
                response_format=_Format if _arg(a, "response_format", bool, False) else None,
                max_completion_tokens=_arg(a, "max_completion_tokens", int, None),
                temperature=_opt_float(a, "temperature"),
                scope=_arg(a, "scope", str, "memory"),
                max_retries=_arg(a, "max_retries", int),
                initial_backoff=1.0,
                max_backoff=_opt_float(a, "max_backoff", 60.0),
                skip_validation=True,
            )
            out["content"] = res.content
            out["usage"] = res.usage.model_dump()
        except Exception as e:  # noqa: BLE001 - the class and text are the result
            out["error"] = {"class": type(e).__name__, "message": str(e)}
        out["requests"] = requests
        out["sleeps"] = sleeps
        return out
    finally:
        httpx2.AsyncClient.send, ocl.asyncio, ocl.datetime, rr.random = saved


@fn("openaicompat.call")
def _call(a):
    """OpenAICompatibleLLM(provider, model, base_url, reasoning_effort, groq_service_tier,
    extra_body).call(messages, response_format=<schemaless format> if response_format,
    max_completion_tokens, temperature, scope, max_retries, max_backoff, skip_validation=True)
    against the scripted "replies". Returns the request bodies, the backoff sleeps, and the
    content and usage or the error's class and str()."""
    return asyncio.run(_run(a))


@fn("openaicompat.sdk_env")
def _sdk_env(a):
    """One "hi" call of the provider ("openai", "anthropic", ...) with "env" added to the environment, over the
    real SDK transport: the caller's stub sees the request. Returns the error's text or None."""
    import os

    provider, env = _arg(a, "provider", str), _arg(a, "env", dict)
    kwargs = {
        "provider": provider,
        "api_key": "k",
        "base_url": _arg(a, "base_url", str, ""),
        "model": "m",
        "timeout": 20.0,
        "default_headers": _arg(a, "default_headers", dict, None),
    }
    if provider == "anthropic":
        cls = _hs("engine.providers.anthropic_llm").AnthropicLLM
    else:
        cls = _hs("engine.providers.openai_compatible_llm").OpenAICompatibleLLM

    async def run():
        await cls(**kwargs).call(messages=[{"role": "user", "content": "hi"}], max_retries=0, scope="memory")

    before = dict(os.environ)
    os.environ.update(env)
    try:
        asyncio.run(run())
    except Exception as e:  # noqa: BLE001 - reported to the caller
        return str(e)
    finally:
        os.environ.clear()
        os.environ.update(before)
    return None


@fn("openaicompat.strip_reasoning_tags")
def _strip_reasoning_tags(a):
    return _hs("engine.providers.openai_compatible_llm")._strip_reasoning_tags(_arg(a, "text", str))


@fn("openaicompat.strip_code_fences")
def _strip_code_fences(a):
    return _hs("engine.providers.openai_compatible_llm")._strip_code_fences(_arg(a, "text", str))


@fn("openaicompat.visible_token_usage")
def _visible_token_usage(a):
    """visible_token_usage on a response whose usage block is "usage" (objects as namespaces)."""
    usage = json.loads(json.dumps(_arg(a, "usage")), object_hook=lambda d: types.SimpleNamespace(**d))
    u = _hs("engine.providers.openai_compatible_llm").visible_token_usage(types.SimpleNamespace(usage=usage))
    return u.model_dump()


def seeds():
    out = []

    def add(name, args, expect="ok"):
        out.append((name, args, expect))

    base = {"provider": "openrouter", "model": "openai/gpt-6-luna", "messages": [{"role": "user", "content": "hi"}], "max_retries": 2}
    add("openaicompat.call", {**base, "replies": [{"content": "ok"}]})
    add("openaicompat.call", {**base, "replies": [{"status": 429, "body": "{}", "headers": {"retry-after": "3600"}}]})
    add("openaicompat.call", {**base, "response_format": True, "replies": [{"content": "{\"a\": [1, 2"}]})
    add("openaicompat.call", {**base, "replies": [{"fail": "conn"}, {"content": "ok"}]})
    add("openaicompat.call", {**base, "replies": []}, "OracleArgError")
    add("openaicompat.strip_reasoning_tags", {"text": "<think>a</think>b"})
    add("openaicompat.strip_code_fences", {"text": "```json\n{}\n```"})
    add("openaicompat.visible_token_usage", {"usage": {"prompt_tokens": 5, "completion_tokens": 9, "total_tokens": 14,
                                                        "completion_tokens_details": {"reasoning_tokens": 4}}})
    return out
