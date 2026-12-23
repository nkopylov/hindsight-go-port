"""knowledge.* oracle functions for internal/knowledge/embed, bankconfig and reranker.

The embedders and the reranker call the server named in {"env": {...}}, which the Go test runs and which records what
it receives. Backoff sleeps are recorded instead of slept, with the middle of their random range.
"""

import asyncio
import base64
import contextlib
import json
import os
import types

from ns_config import _config_for
from oracle_fns import _arg, _hs, fn


@contextlib.contextmanager
def _patched(env, sleeps):
    retry, tei_retry, cfg_mod = _hs("engine.remote_retry"), _hs("engine.tei_retry"), _hs("config")

    async def sleep(seconds):
        sleeps.append(round(seconds, 6))

    middle = types.SimpleNamespace(uniform=lambda lo, hi: lo + (hi - lo) * 0.5)
    patches = [
        (retry, "asyncio", types.SimpleNamespace(sleep=sleep)),
        (retry, "random", middle),
        (retry, "time", types.SimpleNamespace(monotonic=lambda: 0.0)),
        (tei_retry, "random", middle),
    ]
    saved = [(m, n, getattr(m, n)) for m, n, _ in patches]
    saved_env, saved_cache = dict(os.environ), cfg_mod._config_cache
    os.environ.clear()
    os.environ.update(env)
    try:
        cfg_mod._config_cache = cfg_mod.HindsightConfig.from_env()
        for m, n, v in patches:
            setattr(m, n, v)
        yield cfg_mod._config_cache
    finally:
        for m, n, v in saved:
            setattr(m, n, v)
        cfg_mod._config_cache = saved_cache
        os.environ.clear()
        os.environ.update(saved_env)


def _error(e):
    return [type(e).__name__, str(e)]


def _bytes(v):
    return None if v is None else base64.b64decode(v)


async def _embed_run(a):
    kb = _hs("knowledge.embedders")
    emb = _hs("engine.embeddings")
    sleeps = []
    with _patched(_arg(a, "env", dict), sleeps) as cfg:
        try:
            memory = None
            if a.get("memory"):
                memory = emb.create_embeddings_from_env()
                await memory.initialize()
            try:
                e = kb.create_knowledge_embedder(cfg, memory)
            except ValueError as exc:
                return {"create_error": _error(exc)}
            out = {"provider": e.provider, "model": e.model, "modalities": sorted(e.modalities), "calls": []}
            for call in _arg(a, "calls", list):
                try:
                    if "docs" in call:
                        docs = [
                            kb.EmbedInput(
                                modality=d["modality"],
                                text=d.get("text"),
                                data=_bytes(d.get("data")),
                                mime=d.get("mime"),
                                title=d.get("title"),
                                tags=tuple(d.get("tags") or ()),
                                image_tokens=d.get("image_tokens"),
                            )
                            for d in call["docs"]
                        ]
                        res = {"vectors": await e.embed_documents(docs)}
                    else:
                        q = call["query"]
                        res = {"vectors": [await e.embed_query(q.get("text"), _bytes(q.get("image")), _bytes(q.get("video")))]}
                except Exception as exc:
                    res = {"error": _error(exc)}
                res["dimension"] = e.dimension
                res["sleeps"] = sorted(sleeps)
                sleeps.clear()
                out["calls"].append(res)
            return out
        finally:
            await _hs("engine.aiohttp_session").close_loop_sessions()


@fn("knowledge.embed")
def _embed(a):
    return asyncio.run(_embed_run(a))


def _item(v):
    """The arguments come with sorted keys; the service sends type, b64, text."""
    return v if isinstance(v, str) else {k: v[k] for k in ("type", "b64", "text") if k in v}


async def _rerank_run(a):
    ce = _hs("engine.cross_encoder")
    retry = _hs("engine.remote_retry")
    service = _hs("knowledge.service")
    sleeps = []
    with _patched(_arg(a, "env", dict), sleeps):
        client = service.KnowledgeService(None).reranker
        if client is None:
            return {"none": True}
        try:
            policy = ce.reranker_retry_policy()
            try:
                scores = await retry.acall_with_retry(
                    lambda: client.scores(_item(a["query"]), [_item(d) for d in a["docs"]]), policy=policy, budget=policy.new_budget(), provider="kb_reranker"
                )
            except (service.aiohttp.ClientError, service.UpstreamHTTPError, TimeoutError) as exc:
                raise service.KnowledgeBankError(f"knowledge reranker unavailable: {exc}", 503) from exc
            return {"scores": scores, "sleeps": sleeps}
        except Exception as exc:
            return {"error": _error(exc), "sleeps": sleeps}
        finally:
            await _hs("engine.aiohttp_session").close_loop_sessions()


@fn("knowledge.rerank")
def _rerank(a):
    return asyncio.run(_rerank_run(a))


@fn("knowledge.bank_config")
def _bank_config(a):
    """The stored value read, its settings, and both once {"updates"} apply."""
    bc, cfg_mod = _hs("knowledge.bank_config"), _hs("config")
    saved = cfg_mod._config_cache
    cfg_mod._config_cache = _config_for(_arg(a, "env", dict))
    out = {}

    def add(name, make):
        try:
            o = make()
        except Exception as e:
            out[name] = {"error": _error(e)}
            return None
        out[name] = {"stored": json.dumps(bc.to_stored(o)), "settings": bc.resolve(o).model_dump()}
        return o

    try:
        current = add("current", lambda: bc.stored_overrides(a["stored"]))
        if current is not None:
            updates = json.loads(_arg(a, "updates", str))
            add("updated", lambda: bc.validate_overrides(current, updates))
    finally:
        cfg_mod._config_cache = saved
    return out


def seeds():
    env = {"HINDSIGHT_API_LLM_API_KEY": "k"}
    return [
        ("knowledge.embed", {"env": env | {"HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER": "nope"}, "calls": []}, "ok"),
        ("knowledge.rerank", {"env": env, "query": "q", "docs": ["a"]}, "ok"),
        ("knowledge.bank_config", {"env": env, "stored": '{"kb_pdf_bands": true}', "updates": '{"image_tokens": 1}'}, "ok"),
    ]
