"""gemini.* oracle functions for internal/llm/gemini (plan phase 2, P2.14).

gemini.call runs the real LLMProvider(provider="gemini").call, or .call_with_tools, through the
google-genai SDK and its aiohttp transport against a scripted HTTP server on loopback
(GOOGLE_GEMINI_BASE_URL): each request takes the next scripted reply (a JSON or other body with any
status, a dropped connection, or no answer). Backoff sleeps, the SDK's own reconnect sleep included,
are recorded instead of slept, and both random draws are pinned to 0.5. The per-attempt deadline passes
when the server reaches a reply scripted to hang. Trace records are what the span recorder receives.
"""

import asyncio
import http
import json
import os
import types
from contextlib import contextmanager

from oracle_fns import OracleArgError, _arg, _hs, fn



class _Module:
    """A module with some names replaced."""

    def __init__(self, module, **over):
        self.__dict__.update(over)
        self._module = module

    def __getattr__(self, name):
        return getattr(self._module, name)


class _Server:
    def __init__(self, replies):
        self.replies, self.requests = replies, []
        self.hung = asyncio.Event()

    def next(self):
        return self.replies[min(len(self.requests), len(self.replies)) - 1]

    async def handle(self, reader, writer):
        try:
            head = (await reader.readuntil(b"\r\n\r\n")).decode("latin-1").split("\r\n")
            headers = {k.lower(): v.strip() for k, _, v in (line.partition(":") for line in head[1:] if line)}
            body = await reader.readexactly(int(headers.get("content-length", "0")))
            method, path, _ = head[0].split(" ")
            self.requests.append(
                {
                    "method": method,
                    "path": path,
                    "key": headers.get("x-goog-api-key"),
                    "content_type": headers.get("content-type"),
                    "body": json.loads(body),
                }
            )
            r = self.next()
            if r.get("fail") == "timeout":
                self.hung.set()
                await reader.read()
                return
            if r.get("fail") == "disconnect":
                return
            status = r.get("status", 200)
            raw = r["body"] if isinstance(r.get("body"), str) else json.dumps(r.get("body", {}), ensure_ascii=False)
            data = raw.encode("utf-8")
            reason = http.HTTPStatus(status).phrase
            writer.write(
                f"HTTP/1.1 {status} {reason}\r\nContent-Type: {r.get('content_type', 'application/json; charset=UTF-8')}\r\n"
                f"Content-Length: {len(data)}\r\nConnection: close\r\n\r\n".encode()
                + data
            )
            await writer.drain()
        except (ConnectionError, asyncio.IncompleteReadError):
            pass
        finally:
            writer.close()


def response_format(spec):
    """The response model of one of the operations that call an LLM."""
    if spec is None:
        return None
    kind = spec["kind"]
    if kind == "retain":
        import typing

        for clear in typing._cleanups:
            clear()
        a = spec.get("config", {})
        cfg = types.SimpleNamespace(
            retain_extraction_mode=a.get("mode", "concise"),
            retain_custom_instructions=a.get("custom_instructions", ""),
            retain_extract_causal_links=a.get("causal", True),
            llm_supports_string_pattern=a.get("pattern", False),
            retain_optional_fact_dimensions=a.get("optdims", False),
            entity_labels=a.get("entity_labels"),
            entities_allow_free_form=a.get("free_form", True),
            llm_output_language=None,
            retain_mission=None,
        )
        return _hs("engine.retain.fact_extraction")._build_extraction_prompt_and_schema(cfg).response_schema
    if kind == "consolidation":
        return _hs("engine.consolidation.consolidator")._build_fact_response_model(spec["fact_ids"])
    if kind == "dedup":
        return _hs("engine.consolidation.consolidator")._DedupDecision
    if kind == "delta":
        return _hs("engine.reflect.delta_ops").DeltaOperationList
    if kind == "structured":
        capture = types.SimpleNamespace(model=None)

        async def call(**kw):
            capture.model = kw["response_format"]
            raise RuntimeError("captured")

        capture.call = call
        asyncio.run(_hs("engine.reflect.agent")._generate_structured_output("answer", spec["schema"], capture, "oracle"))
        if capture.model is None:
            raise OracleArgError("response_schema refused")
        return capture.model
    raise OracleArgError(f"unknown format kind {kind!r}")


@contextmanager
def _patched(*items):
    saved = [(obj, name, getattr(obj, name)) for obj, name, _ in items]
    for obj, name, value in items:
        setattr(obj, name, value)
    try:
        yield
    finally:
        for obj, name, value in saved:
            setattr(obj, name, value)


def _record(kw):
    err = kw.get("error")
    return {
        **{k: kw.get(k) for k in ("provider", "model", "scope")},
        "messages": [{"role": m["role"], "content": m["content"]} for m in kw["messages"]],
        **{k: kw.get(k) for k in ("response_content", "finish_reason")},
        **{k: kw.get(k) or 0 for k in ("input_tokens", "output_tokens", "cached_tokens", "thoughts_tokens")},
        "error": None if err is None else type(err).__name__,
    }


async def _run(a, model):
    from google.genai import _api_client as gapi

    gl, lw, rr = _hs("engine.providers.gemini_llm"), _hs("engine.llm_wrapper"), _hs("engine.remote_retry")
    tracing, iface = _hs("tracing"), _hs("engine.llm_interface")
    replies = _arg(a, "replies", list)
    if not replies:
        raise OracleArgError("replies must not be empty")
    up = _Server(replies)
    sleeps, records = [], []

    async def fake_sleep(d):
        sleeps.append(d)

    async def wait_for(coro, timeout):
        call, hung = asyncio.ensure_future(coro), asyncio.ensure_future(up.hung.wait())
        await asyncio.wait({call, hung}, return_when=asyncio.FIRST_COMPLETED)
        hung.cancel()
        if call.done():
            return call.result()
        up.hung.clear()
        call.cancel()
        await asyncio.gather(call, return_exceptions=True)
        raise TimeoutError

    half = types.SimpleNamespace(randint=lambda lo, hi: lo + (hi - lo + 1) // 2, uniform=lambda lo, hi: lo + (hi - lo) * 0.5)
    recorder = types.SimpleNamespace(record_llm_call=lambda **kw: records.append(_record(kw)))
    server = await asyncio.start_server(up.handle, "127.0.0.1", 0)
    port = server.sockets[0].getsockname()[1]
    os.environ["GOOGLE_GEMINI_BASE_URL"] = f"http://127.0.0.1:{port}{_arg(a, 'base_path', str, '')}"
    llm = None
    try:
        with _patched(
            (gl, "asyncio", _Module(asyncio, sleep=fake_sleep, wait_for=wait_for)),
            (gapi, "asyncio", _Module(asyncio, sleep=fake_sleep)),
            (gapi, "random", half),
            (rr, "random", half),
            (tracing, "get_span_recorder", lambda: recorder),
        ):
            out = {"content": None, "usage": None, "error": None}
            try:
                llm = lw.LLMProvider(
                    provider="gemini",
                    api_key="k",
                    base_url="http://ignored.invalid",
                    model=_arg(a, "model", str, "gemini-2.5-flash"),
                    gemini_safety_settings=_arg(a, "safety", list, None),
                    gemini_service_tier=_arg(a, "service_tier", str, None),
                    extra_body=_arg(a, "extra_body", dict, None),
                    prompt_cache_enabled=_arg(a, "prompt_cache", bool, False),
                )
                target = llm
                if "bank_safety" in a:
                    target = llm.with_config(types.SimpleNamespace(llm_gemini_safety_settings=a["bank_safety"]))
                retry = {
                    "max_retries": _arg(a, "max_retries", int, 2),
                    "initial_backoff": float(_arg(a, "initial_backoff", (int, float), 1.0)),
                    "max_backoff": float(_arg(a, "max_backoff", (int, float), 60.0)),
                }
                tools = _arg(a, "tools", dict, None)
                if tools is not None:
                    c = tools["tool_choice"]
                    res = await target.call_with_tools(
                        messages=tools["messages"],
                        tools=tools["tools"],
                        max_completion_tokens=tools.get("max_completion_tokens"),
                        scope=tools["scope"],
                        tool_choice=iface.LLMToolChoice(
                            mode=iface.LLMToolChoiceMode(c["mode"]), function_name=c.get("function_name")
                        ),
                        declared_tools=tools.get("declared_tools"),
                        strict_schema=_arg(a, "strict", bool, True),
                        **retry,
                    )
                    result = res.model_dump(mode="json")
                    for call in result["tool_calls"]:
                        if call["id"].startswith("call_"):
                            call["id"] = call["id"][:-12] + "0" * 12
                    out["result"] = result
                elif _arg(a, "verify", bool, False):
                    await llm.verify_connection()
                else:
                    temp = _arg(a, "temperature", (int, float), None)
                    messages, more = _arg(a, "messages", list), {}
                    if _arg(a, "prompt_cache", bool, False):
                        system = "\n\n".join(m["content"] for m in messages if m["role"] == "system")
                        more["prompt_cache"] = iface.PromptCachePrefix(system_instruction=system, response_schema=model)
                    for _ in range(_arg(a, "calls", int, 1)):
                        res = await target.call(
                            messages=messages,
                            response_format=model,
                            max_completion_tokens=_arg(a, "max_completion_tokens", int, None),
                            temperature=None if temp is None else float(temp),
                            scope=_arg(a, "scope", str, "memory"),
                            skip_validation=True,
                            strict_schema=_arg(a, "strict", bool, None),
                            **more,
                            **retry,
                        )
                    out["content"], out["usage"] = res.content, res.usage.model_dump()
            except Exception as e:  # noqa: BLE001 - the class and text are the result
                out["error"] = {"class": type(e).__name__, "message": str(e), "transient": rr.is_transient_remote_error(e),
                                "status": rr.status_code_of(e)}
    finally:
        del os.environ["GOOGLE_GEMINI_BASE_URL"]
        if llm is not None:
            await llm._provider_impl._client.aio.aclose()
        server.close()
    out.update(requests=up.requests, sleeps=sleeps, records=records)
    return out


@fn("gemini.call")
def _call(a):
    """LLMProvider(provider="gemini", model, gemini_safety_settings=safety, gemini_service_tier=service_tier,
    extra_body).call(messages, response_format=<the model "format" names>, ..., skip_validation=True), under
    with_config(llm_gemini_safety_settings=bank_safety) when given; .call_with_tools(**tools) with "tools";
    .verify_connection() with "verify". "prompt_cache" lets the system prompt be cached, "calls" repeats the call. Returns the requests, the sleeps, the trace records, and the content
    and usage (or the tool turn's result) or the error's class, str(), status and transient verdict."""
    return asyncio.run(_run(a, response_format(_arg(a, "format", dict, None))))


@fn("gemini.schema")
def _schema(a):
    """The generation_config fields GeminiLLM.call and the SDK make of a response model."""
    up = {"messages": [{"role": "user", "content": "x"}], "max_retries": 0, "format": _arg(a, "format", dict),
          "replies": [{"body": reply("{}")}]}
    out = _call(up)
    return {"config": out["requests"][0]["body"]["generationConfig"] if out["requests"] else None, "error": out["error"]}


def reply(text, finish="STOP", usage=None):
    return {
        "candidates": [{"content": {"parts": [{"text": text}], "role": "model"}, "finishReason": finish, "index": 0}],
        "usageMetadata": usage or {"promptTokenCount": 7, "candidatesTokenCount": 3, "totalTokenCount": 10},
    }


def seeds():
    base = {"messages": [{"role": "system", "content": "s"}, {"role": "user", "content": "hi"}]}
    ok = {"body": reply("ok")}
    out = []
    for extra in (
        {"replies": [ok]},
        {"replies": [{"status": 429, "body": {"error": {"code": 429, "message": "slow", "status": "RESOURCE_EXHAUSTED"}}}, ok]},
        {"replies": [{"body": reply("not json")}, {"body": reply("{\"facts\": []}")}], "format": {"kind": "retain"}},
        {"replies": [{"fail": "disconnect"}, ok]},
        {"replies": [{"fail": "timeout"}, ok]},
    ):
        out.append(("gemini.call", {**base, **extra}, "ok"))
    out.append(("gemini.call", {**base, "replies": []}, "OracleArgError"))
    for f in ({"kind": "consolidation", "fact_ids": ["F1"]}, {"kind": "dedup"}, {"kind": "delta"}):
        out.append(("gemini.schema", {"format": f}, "ok"))
    return out
