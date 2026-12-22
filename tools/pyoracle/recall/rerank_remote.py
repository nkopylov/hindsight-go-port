"""recall.rerank_remote: the configured reranker chain of 1.3.0 against a scripted /rerank server (plan phase 5 P5.30).

create_cross_encoder_from_env builds the chain from {"env": {...}}; "{url}" in a value is the scripted server.
replies are its answers in order (the last one repeats): {"status", "body"[, "headers"]}, {"close": true} (the
connection is dropped) or {"hang": true} (no answer until the client gives up). Backoff sleeps are recorded instead
of slept, jitter is 1.0 (TEI's random.uniform the middle of its range) and the monotonic clock stands still between
calls unless "advance" moves it. A tei member asks /info in initialize(); a failure there is "init_error".
"hosted" reports errors the way scripted.py does.
"""

import asyncio
import os
import types

import scripted
from oracle_fns import OracleArgError, _arg, _f64_bits, _hs, fn

_HEADERS = ("authorization", "content-type", "user-agent", "x-hindsight-bank-id")


def _config(env):
    cfg_mod = _hs("config")
    saved = dict(os.environ)
    os.environ.clear()
    os.environ.update(env)
    try:
        return cfg_mod.HindsightConfig.from_env()
    finally:
        os.environ.clear()
        os.environ.update(saved)


def _error(e):
    return [type(e).__name__, str(e)]


async def _run(a, ce, retry, trace, schema, tei_retry):
    from aiohttp import web

    replies = _arg(a, "replies", list)
    hosted = _arg(a, "hosted", bool, False)
    requests, sleeps, traces, tokens = [], [], [], []

    def error(e):
        return scripted.error(e, url) if hosted else [c.replace(url, "{url}") for c in _error(e)]
    now = [0.0]
    released = asyncio.Event()

    async def handler(request):
        if request.path == scripted.TOKEN_PATH:
            return await scripted.token(request, tokens)
        reply = replies[min(len(requests), len(replies) - 1)]
        requests.append(
            {
                "method": request.method,
                "path": request.path,
                "headers": {k: request.headers[k] for k in _HEADERS if k in request.headers},
                "body": (await request.read()).decode(),
            }
            | scripted.origin(request)
        )
        if reply.get("hang"):
            await released.wait()
        if reply.get("close"):
            request.transport.close()
            return web.Response()
        return web.Response(
            status=reply.get("status", 200), text=reply["body"], content_type="application/json", headers=reply.get("headers")
        )

    async def sleep(seconds):
        sleeps.append(round(seconds, 6))

    class _Recorder:
        def record_llm_call(self, **kw):
            out = kw["response_content"]
            traces.append(
                {
                    "provider": kw["provider"],
                    "model": kw["model"],
                    "scope": kw["scope"],
                    "input": kw["structured_input"],
                    "output": out and {k: [{"f64": _f64_bits(s)} for s in v] for k, v in out.items()},
                    "input_count": kw["input_count"],
                    "error": (scripted.error_class(kw["error"]) if hosted else type(kw["error"]).__name__)
                    if kw["error"]
                    else None,
                }
            )

    clock = types.SimpleNamespace(monotonic=lambda: now[0])
    ce_asyncio = types.SimpleNamespace(**{k: getattr(asyncio, k) for k in dir(asyncio) if not k.startswith("__")})
    ce_asyncio.sleep = sleep
    patches = [
        (ce, "asyncio", ce_asyncio),
        (tei_retry, "random", types.SimpleNamespace(uniform=lambda lo, hi: lo + (hi - lo) * 0.5)),
        (retry, "asyncio", types.SimpleNamespace(sleep=sleep)),
        (retry, "random", types.SimpleNamespace(uniform=lambda lo, hi: lo + (hi - lo) * 0.5)),
        (retry, "time", clock),
        (ce, "time", clock),
        (trace, "get_span_recorder", lambda: _Recorder()),
    ]
    server = web.Server(handler)
    runner = web.ServerRunner(server)
    await runner.setup()
    site = web.TCPSite(runner, "127.0.0.1", 0, shutdown_timeout=0)
    await site.start()
    url = "http://127.0.0.1:%d" % runner.addresses[0][1]
    cfg_mod = _hs("config")
    saved_cache = cfg_mod._config_cache
    saved = [(m, n, getattr(m, n)) for m, n, _ in patches]
    bank = schema._current_bank_id.set(_arg(a, "bank_id", str, None))
    out = {"calls": []}
    env, undo = scripted.redirect(_arg(a, "env", dict), url)
    try:
        cfg_mod._config_cache = _config(env)
        for m, n, v in patches:
            setattr(m, n, v)
        try:
            encoder = ce.create_cross_encoder_from_env()
        except ValueError as e:
            return {"create_error": _error(e)}
        out["primary"] = encoder.primary_provider_name
        calls = _arg(a, "calls", list)
        try:
            await encoder.initialize()
        except Exception as e:
            out["init_error"] = error(e)
            calls = []
        for call in calls:
            now[0] += call.get("advance", 0)
            token = ce._served_provider.set(None)
            try:
                scores = await encoder.predict([tuple(p) for p in call["pairs"]])
                res = {"scores": [{"f64": _f64_bits(float(s))} for s in scores]}
            except Exception as e:
                res = {"error": error(e)}
            res["served"] = ce._served_provider.get()
            res["provider"] = encoder.provider_name
            ce._served_provider.reset(token)
            out["calls"].append(res)
    finally:
        schema._current_bank_id.reset(bank)
        for m, n, v in saved:
            setattr(m, n, v)
        cfg_mod._config_cache = saved_cache
        undo()
        await _hs("engine.aiohttp_session").close_loop_sessions()
        released.set()
        await runner.cleanup()
    out.update(requests=requests, sleeps=sleeps, traces=traces)
    if tokens:
        out["tokens"] = tokens
    return out


@fn("recall.rerank_remote")
def _rerank_remote(a):
    env = _arg(a, "env", dict)
    if not all(isinstance(k, str) and isinstance(v, str) for k, v in env.items()):
        raise OracleArgError("env must map str to str")
    mods = [
        _hs(m)
        for m in ("engine.cross_encoder", "engine.remote_retry", "engine.llm_trace", "schema_context", "engine.tei_retry")
    ]
    return asyncio.run(_run(a, *mods))


def seeds():
    env = {
        "HINDSIGHT_API_RERANKER_PROVIDER": "siliconflow",
        "HINDSIGHT_API_RERANKER_SILICONFLOW_API_KEY": "k",
        "HINDSIGHT_API_RERANKER_SILICONFLOW_BASE_URL": "{url}",
    }
    ok = {"body": '{"results": [{"index": 1, "relevance_score": 0.25}, {"index": 0, "relevance_score": 1}]}'}
    calls = [{"pairs": [["q", "a"], ["q", "b"]]}]
    return [
        ("recall.rerank_remote", {"env": env, "replies": [ok], "calls": calls}, "ok"),
        ("recall.rerank_remote", {"env": env, "replies": [{"status": 503, "body": "x"}, ok], "calls": calls}, "ok"),
        (
            "recall.rerank_remote",
            {"env": env | {"HINDSIGHT_API_RERANKER_1_PROVIDER": "rrf"}, "replies": [{"status": 400, "body": "x"}], "calls": calls},
            "ok",
        ),
        ("recall.rerank_remote", {"env": {"HINDSIGHT_API_RERANKER_PROVIDER": "cohere"}, "replies": [ok], "calls": calls}, "ok"),
    ]
