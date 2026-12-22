"""embeddings.* oracle functions for internal/embeddings (plan phase 2, P2.11).

embeddings.truncate_inputs runs the input-token cap of generate_embeddings_batch
(retain/embedding_utils._truncate_inputs) on a real OpenAIEmbeddings backend, under a config
whose HINDSIGHT_API_TOKENIZER_ENCODING is the given encoding.

embeddings.tei_remote builds the embeddings backend of {"env": {...}} ("{url}" is a scripted
server, as in recall.rerank_remote), initializes it and plays "calls": {"texts", "input_type"}
through generate_embeddings_batch, or {"ensure": true} through ensure_embeddings_reachable.
The hosted providers use it too: see scripted.py for requests to fixed hosts, Google sign-in and
errors of vendor SDKs. They name the request headers to record in "headers".
Backoff sleeps are recorded instead of slept and TEI's random.uniform is the middle of its range.
"""

import asyncio
import dataclasses
import os
import types

import scripted
from oracle_fns import OracleArgError, _arg, _hs, _tok_out, _tok_text, fn


@fn("embeddings.truncate_inputs")
def _truncate_inputs(a):
    texts, hexed = _tok_text(a, "texts")
    if not isinstance(texts, list):
        raise OracleArgError("texts must be a list")
    input_type = _arg(a, "input_type", str, "document")
    if input_type not in ("document", "query"):
        raise OracleArgError("input_type must be document or query")
    cfg_mod = _hs("config")
    te = _hs("engine.token_encoding")
    emb = _hs("engine.embeddings").OpenAIEmbeddings(
        api_key="k",
        model=_arg(a, "model", str),
        query_prefix=_arg(a, "query_prefix", str, ""),
        passage_prefix=_arg(a, "passage_prefix", str, ""),
    )
    saved = cfg_mod._config_cache
    cfg = cfg_mod._get_raw_config() if saved is None else saved
    cfg_mod._config_cache = dataclasses.replace(cfg, tokenizer_encoding=_arg(a, "tokenizer_encoding", str, "o200k_base"))
    te._load_encoding.cache_clear()
    try:
        out = _hs("engine.retain.embedding_utils")._truncate_inputs(texts, _arg(a, "max_input_tokens", int), emb, input_type)
    finally:
        cfg_mod._config_cache = saved
        te._load_encoding.cache_clear()
    return {"encoding": emb.tokenizer_encoding, "texts": [_tok_out(t, hexed) for t in out]}


_TEI_HEADERS = ("content-type", "user-agent", "accept")


def _tei_config(env):
    saved = dict(os.environ)
    os.environ.clear()
    os.environ.update(env)
    try:
        return _hs("config").HindsightConfig.from_env()
    finally:
        os.environ.clear()
        os.environ.update(saved)


async def _tei_run(a):
    from aiohttp import web

    emb = _hs("engine.embeddings")
    eu = _hs("engine.retain.embedding_utils")
    tei_retry = _hs("engine.tei_retry")
    retry = _hs("engine.remote_retry")
    trace = _hs("engine.llm_trace")
    cfg_mod = _hs("config")
    replies = _arg(a, "replies", list)
    requests, sleeps, traces = [], [], []

    hosted = "headers" in a
    headers = _arg(a, "headers", list, None) or _TEI_HEADERS
    tokens = []

    async def handler(request):
        if request.path == scripted.TOKEN_PATH:
            return await scripted.token(request, tokens)
        reply = replies[min(len(requests), len(replies) - 1)]
        requests.append(
            {
                "method": request.method,
                "path": request.path,
                "headers": {k: request.headers[k] for k in headers if k in request.headers},
                "body": (await request.read()).decode(),
            }
            | scripted.origin(request)
        )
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
            traces.append(
                {
                    "provider": kw["provider"],
                    "model": kw["model"],
                    "scope": kw["scope"],
                    "input": kw["structured_input"],
                    "input_count": kw["input_count"],
                    "input_tokens": kw["input_tokens"],
                    "error": (scripted.error_class(kw["error"]) if hosted else type(kw["error"]).__name__)
                    if kw["error"]
                    else None,
                }
            )

    emb_asyncio = types.SimpleNamespace(**{k: getattr(asyncio, k) for k in dir(asyncio) if not k.startswith("__")})
    emb_asyncio.sleep = sleep
    patches = [
        (emb, "asyncio", emb_asyncio),
        (tei_retry, "random", types.SimpleNamespace(uniform=lambda lo, hi: lo + (hi - lo) * 0.5)),
        (retry, "asyncio", types.SimpleNamespace(sleep=sleep)),
        (retry, "random", types.SimpleNamespace(uniform=lambda lo, hi: lo + (hi - lo) * 0.5)),
        (retry, "time", types.SimpleNamespace(monotonic=lambda: 0.0)),
        (trace, "get_span_recorder", lambda: _Recorder()),
    ]
    server = web.Server(handler)
    runner = web.ServerRunner(server)
    await runner.setup()
    site = web.TCPSite(runner, "127.0.0.1", 0, shutdown_timeout=0)
    await site.start()
    url = "http://127.0.0.1:%d" % runner.addresses[0][1]

    def error(e):
        return scripted.error(e, url) if hosted else [type(e).__name__, str(e).replace(url, "{url}")]

    saved_cache = cfg_mod._config_cache
    saved = [(m, n, getattr(m, n)) for m, n, _ in patches]
    out = {"calls": []}
    env, undo = scripted.redirect(_arg(a, "env", dict), url)
    try:
        cfg_mod._config_cache = _tei_config(env)
        for m, n, v in patches:
            setattr(m, n, v)
        try:
            backend = emb.create_embeddings_from_env()
        except ValueError as e:
            return {"create_error": error(e)}
        calls = _arg(a, "calls", list)
        try:
            await backend.initialize()
            out["model_id"] = emb.embedding_model_id(backend)
        except Exception as e:
            out["init_error"] = error(e)
            calls = []
        for call in calls:
            try:
                if call.get("ensure"):
                    await eu.ensure_embeddings_reachable(backend)
                    res = {"ok": True}
                else:
                    res = {"vectors": await eu.generate_embeddings_batch(backend, call["texts"], call["input_type"])}
            except Exception as e:
                res = {"error": error(e)}
            res["down"] = eu._is_down(backend)
            out["calls"].append(res)
    finally:
        for m, n, v in saved:
            setattr(m, n, v)
        cfg_mod._config_cache = saved_cache
        undo()
        await _hs("engine.aiohttp_session").close_loop_sessions()
        await runner.cleanup()
    out.update(requests=requests, sleeps=sleeps, traces=traces)
    if tokens:
        out["tokens"] = tokens
    return out


@fn("embeddings.tei_remote")
def _tei_remote(a):
    env = _arg(a, "env", dict)
    if not all(isinstance(k, str) and isinstance(v, str) for k, v in env.items()):
        raise OracleArgError("env must map str to str")
    return asyncio.run(_tei_run(a))


def seeds():
    out = []

    def add(name, args, expect="ok"):
        out.append((name, args, expect))

    long = "Мама 👨‍👩‍👧 сказала: ужин в 19:00, приходи вовремя. " * 900
    add("embeddings.truncate_inputs", {"texts": [long, "short"], "max_input_tokens": 8192, "model": "openai/text-embedding-3-small"})
    add("embeddings.truncate_inputs", {"texts": [long], "max_input_tokens": 8192, "model": "text-embedding-3-small"})
    add("embeddings.truncate_inputs", {"texts": ["one two three four five six"], "max_input_tokens": 5, "model": "m",
                                       "query_prefix": "query: ", "input_type": "query"})
    add("embeddings.truncate_inputs", {"texts": ["x y"], "max_input_tokens": 1, "model": "m", "passage_prefix": "a long passage prefix"})
    add("embeddings.truncate_inputs", {"texts": ["x"], "max_input_tokens": 3, "model": "m", "input_type": "bogus"}, "OracleArgError")
    tei_env = {"HINDSIGHT_API_EMBEDDINGS_PROVIDER": "tei", "HINDSIGHT_API_EMBEDDINGS_TEI_URL": "{url}"}
    add("embeddings.tei_remote", {"env": tei_env, "replies": [{"body": '{"model_id": "m"}'}, {"body": "[[0.5, 0.25]]"}],
                                  "calls": [{"texts": ["a"], "input_type": "document"}]})
    return out


@fn("embeddings.sdk_versions")
def sdk_versions(a):
    from importlib.metadata import version

    return {name: version(name) for name in ("cohere", "google-genai")}
