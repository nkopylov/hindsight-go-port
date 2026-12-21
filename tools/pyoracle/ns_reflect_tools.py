"""reflect.tools_on_db: the reflect tool bodies (engine/reflect/tools.py) on a real database (plan P5.11).

reflect.tools_on_db {"dsn", "env": {HINDSIGHT_API_*: str}, "bank_id", "embeddings": {text: [float]},
"cases": [{"tool", ...arguments}]} runs each case's tool_* function on a MemoryEngine over dsn (mock
LLM, an embeddings stub that answers only the texts in "embeddings", the rrf passthrough reranker, the
en/ru/de dateparser analyzer) under exactly env. The process runs under the harness clock (libfaketime),
so recall's recency and the analyzer's reference date are the clock file's.

Each answer is {"out": json.dumps(result, default=str, ensure_ascii=False), "windows": [[ISO, ISO] |
null] (the temporal arm's window of every recall the case made), "returned": [MemoryFact dump] (recall
and expand only)} or {"error": [class, str(e)]}.
"""

import datetime as _dt
import json

import temporal as _temporal
from ns_tags import _groups
from oracle_fns import OracleArgError, _arg, _hs, fn
from recall.arms import _loop
from recall.consolidation import _env

_ENGINES = {}
_VECTORS = {}


def _stub_embeddings():
    base = _hs("engine.embeddings").Embeddings

    class _Stub(base):
        @property
        def provider_name(self):
            return "stub"

        @property
        def dimension(self):
            return 1536

        async def initialize(self):
            pass

        async def encode(self, texts):
            out = []
            for t in texts:
                if t not in _VECTORS:
                    raise RuntimeError(f"no stub vector for {t!r}")
                out.append(list(_VECTORS[t]))
            return out

    return _Stub()


async def _engine(dsn, env_key):
    eng = _ENGINES.get((dsn, env_key))
    if eng is None:
        me = _hs("engine.memory_engine")
        ce = _hs("engine.cross_encoder")
        tb = _hs("engine.task_backend")
        eng = me.MemoryEngine(
            db_url=dsn,
            memory_llm_provider="mock",
            memory_llm_api_key="",
            memory_llm_model="mock",
            embeddings=_stub_embeddings(),
            cross_encoder=ce.RRFPassthroughCrossEncoder(),
            query_analyzer=_temporal._analyzer(_temporal.DEFAULT_LANGUAGES),
            pool_min_size=1,
            pool_max_size=4,
            run_migrations=False,
            skip_llm_verification=True,
            task_backend=tb.SyncTaskBackend(),
        )
        await eng.initialize()
        _ENGINES[(dsn, env_key)] = eng
    return eng


def _dt_opt(v):
    return None if v is None else _dt.datetime.fromisoformat(v)


def _fact(f):
    return {
        "id": f.id,
        "text": f.text,
        "fact_type": f.fact_type,
        "context": f.context,
        "occurred_start": f.occurred_start,
        "occurred_end": f.occurred_end,
    }


async def _call(eng, bank_id, c, rc):
    tools = _hs("engine.reflect.tools")
    embedding_utils = _hs("engine.retain.embedding_utils")
    tool = c["tool"]
    backend = await eng._get_backend()
    filt = {
        "tags": c.get("tags"),
        "tags_match": c.get("tags_match", "any"),
        "tag_groups": _groups(c.get("tag_groups")),
    }
    window = {"created_after": _dt_opt(c.get("created_after")), "created_before": _dt_opt(c.get("created_before"))}
    if tool == "search_mental_models":
        q = c["query"]
        emb = (await embedding_utils.generate_embeddings_batch(eng.embeddings, [q], input_type="query"))[0]
        async with backend.acquire() as conn:
            return await tools.tool_search_mental_models(
                eng,
                conn,
                bank_id,
                q,
                emb,
                max_results=c["max_results"],
                full_pages_max_tokens=c["full_pages_max_tokens"],
                exclude_ids=c.get("exclude_ids"),
                last_memory_write_at=_dt_opt(c.get("watermark")),
                enable_text_search=c.get("enable_text_search", True),
                **filt,
            )
    if tool == "read_mental_models":
        async with backend.acquire() as conn:
            return await tools.tool_read_mental_models(
                conn, bank_id, c["ids"], max_tokens=c["max_tokens"], tag_scope=_groups(c.get("tag_scope"))
            )
    if tool == "search_observations":
        return await tools.tool_search_observations(
            eng,
            bank_id,
            c["query"],
            rc,
            max_tokens=c["max_tokens"],
            pending_consolidation=c["pending_consolidation"],
            source_facts_max_tokens=c["source_facts_max_tokens"],
            include_entities=c["include_entities"],
            **filt,
            **window,
        )
    if tool == "recall":
        return await tools.tool_recall(
            eng,
            bank_id,
            c["query"],
            rc,
            max_tokens=c["max_tokens"],
            connection_budget=c["connection_budget"],
            max_chunk_tokens=c["max_chunk_tokens"],
            fact_types=c.get("fact_types"),
            include_chunks=c["include_chunks"],
            include_documents=True,
            kb_images=0,
            **filt,
            **window,
        )
    if tool == "expand":
        async with backend.acquire() as conn:
            return await tools.tool_expand(conn, bank_id, c["memory_ids"], **filt)
    raise OracleArgError(f"unknown tool {tool!r}")


async def _run(a, env_key):
    from hindsight_api.models import RequestContext

    retrieval = _hs("engine.search.retrieval")
    tools = _hs("engine.reflect.tools")
    eng = await _engine(_arg(a, "dsn", str), env_key)
    bank_id = _arg(a, "bank_id", str)
    _VECTORS.clear()
    _VECTORS.update(_arg(a, "embeddings", dict))
    original = retrieval.resolve_temporal_constraint
    windows = []

    async def _recording(*args, **kw):
        w = await original(*args, **kw)
        windows.append(w)
        return w

    retrieval.resolve_temporal_constraint = _recording
    out = []
    try:
        for c in _arg(a, "cases", list):
            windows.clear()
            try:
                res = await _call(eng, bank_id, c, RequestContext(internal=True))
            except OracleArgError:
                raise
            except Exception as e:  # noqa: BLE001
                out.append({"error": [type(e).__name__, str(e)]})
                continue
            ans = {
                "out": json.dumps(res, default=str, ensure_ascii=False),
                "windows": [None if w is None else [w[0].isoformat(), w[1].isoformat()] for w in windows],
            }
            if c["tool"] in ("recall", "expand"):
                ans["returned"] = [_fact(f) for f in tools.returned_memories(c["tool"], res)]
            out.append(ans)
    finally:
        retrieval.resolve_temporal_constraint = original
    return out


@fn("reflect.tools_on_db")
def _tools_on_db(a):
    env = _arg(a, "env", dict, {})
    if not all(k.startswith("HINDSIGHT_API_") and isinstance(v, str) for k, v in env.items()):
        raise OracleArgError("env must map HINDSIGHT_API_* names to str")
    with _env(env):
        return _loop().run_until_complete(_run(a, tuple(sorted(env.items()))))

