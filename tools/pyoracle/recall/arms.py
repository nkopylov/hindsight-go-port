"""recall.* arm oracle functions (plan phase 3 P3.10).

recall.select_with_temporal_coverage {"pool": [{"id", "similarity": {"f64"}, "occurred_start", "mentioned_at",
"occurred_end"}], "start", "end", "limit", "n_buckets"} -> the selected ids in order. Datetimes are oracle_fns
component objects; a missing or null one is None.

recall.row_proximity {"row": {"occurred_start", "occurred_end", "mentioned_at"}, "start", "end"} -> {"f64"} or null.

recall.arms runs PostgresMemories.recall_unified of the reference on a live database:
{"dsn" (null: a connection that answers every query with no rows), "env": {HINDSIGHT_API_*: str}, "bank_id", "fact_types", "query_text", "query_embedding" (the str(list)
text recall binds), "limit", "tags", "tags_match", "tag_groups" (RecallRequest JSON), "created_after",
"created_before" (ISO or null), "min_semantic", "min_keyword", "enable_text_search", "enable_graph",
"window": null | [start ISO, end ISO] | {"analyze": reference ISO}}.
The config is HindsightConfig.from_env() under exactly env. {"analyze": ref} takes the window from
extract_temporal_constraint with the en/ru/de dateparser analyzer and reference date ref. "graph": "stub" (default)
makes the graph arm a stub that records the seeds it is handed and returns nothing; "graph": "link_expansion" records
the seeds and runs the reference LinkExpansionRetriever (P3.11) on a pool that logs its fetches as "graph_sql":
[{"sql", "args"}] (args encoded as in gen_recall_sql, datetimes in UTC). "graph_timeout": true makes the
retriever's expansion wait_for time out before the query is sent. The answer is
{"window": [ISO, ISO] | null, "temporal_threshold", "by_type": {ft: {"semantic", "bm25", "temporal", "graph"}},
"graph_calls": [{"fact_type", "seeds": [ids] | null}], "combined": {"semantic", "bm25", "graph", "temporal"}};
"combined" is the engine's per-arm concatenation in request order and stable sort (memory_engine.py:10579-10613),
transcribed because it is inline in _search_with_retries. Each result is a RetrievalResult with dates as ISO,
floats as {"f64"} and metadata as json.dumps(json.loads(text)).
"""

import asyncio
import contextlib
import datetime as _dt
import json
import logging
import os
import types as _types

import temporal as _temporal
from oracle_fns import OracleArgError, _arg, _datetime, _f64_bits, _float, _hs, fn


def _bits(x):
    return None if x is None else {"f64": _f64_bits(x)}


def _opt_dt(a, key):
    v = a.get(key)
    return None if v is None else _datetime(v)


@fn("recall.select_with_temporal_coverage")
def _select_with_temporal_coverage(a):
    rows = []
    for r in _arg(a, "pool", list):
        rows.append(
            {
                "id": _arg(r, "id", str),
                "similarity": _float(_arg(r, "similarity")),
                "occurred_start": _opt_dt(r, "occurred_start"),
                "mentioned_at": _opt_dt(r, "mentioned_at"),
                "occurred_end": _opt_dt(r, "occurred_end"),
            }
        )
    rec = _hs("engine.memories.pg.recall")
    out = rec._select_with_temporal_coverage(
        rows, _datetime(_arg(a, "start")), _datetime(_arg(a, "end")), _arg(a, "limit", int), _arg(a, "n_buckets", int)
    )
    return [r["id"] for r in out]


@fn("recall.row_proximity")
def _row_proximity(a):
    r = _arg(a, "row", dict)
    row = {k: _opt_dt(r, k) for k in ("occurred_start", "occurred_end", "mentioned_at")}
    rec = _hs("engine.memories.pg.recall")
    return _bits(rec._row_proximity(row, _datetime(_arg(a, "start")), _datetime(_arg(a, "end"))))


_LOOP = None
_BACKENDS = {}


def _loop():
    global _LOOP
    if _LOOP is None:
        _LOOP = asyncio.new_event_loop()
    return _LOOP


class _EmptyConn:
    backend_type = "postgresql"

    async def fetch(self, sql, *args):
        return []


class _EmptyPool:
    async def acquire(self):
        return _EmptyConn()

    async def release(self, conn):
        pass


async def _backend(dsn):
    if dsn is None:
        return _EmptyPool()
    b = _BACKENDS.get(dsn)
    if b is None:
        from hindsight_api.engine.db.postgresql import PostgreSQLBackend

        b = PostgreSQLBackend()
        await b.initialize(dsn, min_size=1, max_size=4)
        _BACKENDS[dsn] = b
    return b


def _iso(d):
    return None if d is None else d.isoformat()


def _metadata(m):
    if m is None:
        return None
    if isinstance(m, str):
        m = json.loads(m)
    return json.dumps(m)


def _result(r):
    return {
        "id": r.id,
        "text": r.text,
        "fact_type": r.fact_type,
        "context": r.context,
        "event_date": _iso(r.event_date),
        "occurred_start": _iso(r.occurred_start),
        "occurred_end": _iso(r.occurred_end),
        "mentioned_at": _iso(r.mentioned_at),
        "document_id": r.document_id,
        "chunk_id": r.chunk_id,
        "tags": r.tags,
        "metadata": _metadata(r.metadata),
        "proof_count": r.proof_count,
        "similarity": _bits(r.similarity),
        "bm25_score": _bits(r.bm25_score),
        "activation": _bits(r.activation),
        "temporal_score": _bits(r.temporal_score),
        "temporal_proximity": _bits(r.temporal_proximity),
    }


def _combine(fact_types, unified):
    semantic, bm25, graph, temporal = [], [], [], []
    for ft in fact_types:
        arms = unified.get(ft)
        if not arms:
            continue
        semantic.extend(arms.semantic)
        bm25.extend(arms.bm25)
        graph.extend(arms.graph)
        if arms.temporal:
            temporal.extend(arms.temporal)
    if not temporal:
        temporal = None
    semantic.sort(key=lambda r: r.similarity if hasattr(r, "similarity") else 0, reverse=True)
    bm25.sort(key=lambda r: r.bm25_score if hasattr(r, "bm25_score") else 0, reverse=True)
    graph.sort(key=lambda r: r.activation if hasattr(r, "activation") else 0, reverse=True)
    if temporal:
        temporal.sort(key=lambda r: r.temporal_score or 0, reverse=True)
    return {
        "semantic": [_result(r) for r in semantic],
        "bm25": [_result(r) for r in bm25],
        "graph": [_result(r) for r in graph],
        "temporal": None if temporal is None else [_result(r) for r in temporal],
    }


def _window(a):
    w = a.get("window")
    if w is None:
        return None
    if isinstance(w, list) and len(w) == 2:
        return (_dt.datetime.fromisoformat(w[0]), _dt.datetime.fromisoformat(w[1]))
    if isinstance(w, dict) and isinstance(w.get("analyze"), str):
        te = _hs("engine.search.temporal_extraction")
        ref = _dt.datetime.fromisoformat(w["analyze"])
        analyzer = _temporal._analyzer(_temporal.DEFAULT_LANGUAGES)
        return te.extract_temporal_constraint(_arg(a, "query_text", str), reference_date=ref, analyzer=analyzer)
    raise OracleArgError("window must be null, [start, end] or {'analyze': ref}")


def _opt_iso(a, key):
    v = a.get(key)
    return None if v is None else _dt.datetime.fromisoformat(v)


def _opt_num(a, key):
    v = a.get(key)
    return None if v is None else _float(v)


def _encode(v):
    if v is None or isinstance(v, (bool, int, str)):
        return v
    if isinstance(v, float):
        return {"float": repr(v)}
    if isinstance(v, _dt.datetime):
        v = v.replace(tzinfo=_dt.timezone.utc) if v.tzinfo is None else v.astimezone(_dt.timezone.utc)
        return {"datetime": v.isoformat()}
    if isinstance(v, (list, tuple)):
        return [_encode(x) for x in v]
    return str(v)


class _RecConn:
    def __init__(self, inner, log):
        self._inner = inner
        self._log = log

    async def fetch(self, sql, *args):
        self._log.append({"sql": sql, "args": [_encode(a) for a in args]})
        return await self._inner.fetch(sql, *args)

    def __getattr__(self, name):
        return getattr(self._inner, name)


class _RecPool:
    _wraps_backend = True

    def __init__(self, inner, log):
        self._inner = inner
        self._log = log

    @contextlib.asynccontextmanager
    async def acquire(self):
        async with self._inner.acquire() as conn:
            yield _RecConn(conn, self._log)

    def __getattr__(self, name):
        return getattr(self._inner, name)


class _GraphStub:
    def __init__(self, inner=None):
        self.calls = []
        self.sql = []
        self._inner = inner

    async def retrieve(self, **kw):
        seeds = kw.get("preselected_semantic_seeds")
        self.calls.append({"fact_type": kw["fact_type"], "seeds": None if seeds is None else [s.id for s in seeds]})
        if self._inner is None:
            return _types.SimpleNamespace(results=[])
        return await self._inner.retrieve(**{**kw, "pool": _RecPool(kw["pool"], self.sql)})


class _TimeoutAsyncio:
    """asyncio for link_expansion whose wait_for times out before the awaitable runs."""

    TimeoutError = asyncio.TimeoutError

    @staticmethod
    async def wait_for(aw, timeout):
        aw.close()
        raise asyncio.TimeoutError

    def __getattr__(self, name):
        return getattr(asyncio, name)


@contextlib.contextmanager
def _graph_timeout(on):
    if not on:
        yield
        return
    le = _hs("engine.memories.pg.link_expansion")
    log = logging.getLogger(le.__name__)
    level = log.level
    le.asyncio = _TimeoutAsyncio()
    log.setLevel(logging.ERROR)
    try:
        yield
    finally:
        le.asyncio = asyncio
        log.setLevel(level)


async def _run_arms(a, groups, window, threshold):
    from hindsight_api.engine.db_budget import budgeted_operation
    from hindsight_api.engine.memories.postgres import PostgresMemories
    from hindsight_api.engine.search import retrieval

    backend = await _backend(_arg(a, "dsn", str, None))
    graph = _arg(a, "graph", str, "stub")
    if graph not in ("stub", "link_expansion"):
        raise OracleArgError("graph must be 'stub' or 'link_expansion'")
    inner = None
    if graph == "link_expansion":
        inner = _hs("engine.memories.pg.link_expansion").LinkExpansionRetriever()
    stub = _GraphStub(inner)
    retrieval.set_default_graph_retriever(stub)
    fact_types = list(_arg(a, "fact_types", list))
    try:
        async with budgeted_operation(max_connections=_arg(a, "connection_budget", int, 4)) as op:
            unified = await PostgresMemories({}).recall_unified(
                conn=op.wrap_pool(backend),
                bank_id=_arg(a, "bank_id", str),
                fact_types=fact_types,
                query_embedding=_arg(a, "query_embedding", str),
                query_text=_arg(a, "query_text", str),
                limit=_arg(a, "limit", int),
                temporal_window=window,
                temporal_semantic_threshold=threshold,
                tags=a.get("tags"),
                tags_match=_arg(a, "tags_match", str, "any"),
                tag_groups=groups,
                created_after=_opt_iso(a, "created_after"),
                created_before=_opt_iso(a, "created_before"),
                min_semantic=_opt_num(a, "min_semantic"),
                min_keyword=_opt_num(a, "min_keyword"),
                enable_text_search=_arg(a, "enable_text_search", bool),
                enable_graph=_arg(a, "enable_graph", bool),
            )
    finally:
        retrieval.set_default_graph_retriever(None)
    by_type = {
        ft: {
            "semantic": [_result(r) for r in arms.semantic],
            "bm25": [_result(r) for r in arms.bm25],
            "temporal": [_result(r) for r in arms.temporal],
            "graph": [_result(r) for r in arms.graph],
        }
        for ft, arms in unified.items()
    }
    out = {"by_type": by_type, "graph_calls": stub.calls, "combined": _combine(fact_types, unified)}
    if inner is not None:
        out["graph_sql"] = stub.sql
    return out


@fn("recall.arms")
def _arms(a):
    from pydantic import TypeAdapter

    cfg = _hs("config")
    env = _arg(a, "env", dict, {})
    if not all(k.startswith("HINDSIGHT_API_") and isinstance(v, str) for k, v in env.items()):
        raise OracleArgError("env must map HINDSIGHT_API_* names to str")
    groups = a.get("tag_groups")
    if groups is not None:
        groups = TypeAdapter(list[_hs("engine.search.tags").TagGroup]).validate_python(groups)
    saved = {k: v for k, v in os.environ.items() if k.startswith("HINDSIGHT_API_")}
    for k in saved:
        del os.environ[k]
    os.environ.update(env)
    cfg.clear_config_cache()
    try:
        threshold = cfg.get_config().temporal_semantic_min_similarity
        window = _window(a)
        with _graph_timeout(_arg(a, "graph_timeout", bool, False)):
            out = _loop().run_until_complete(_run_arms(a, groups, window, threshold))
    finally:
        for k in [k for k in os.environ if k.startswith("HINDSIGHT_API_")]:
            del os.environ[k]
        os.environ.update(saved)
        cfg.clear_config_cache()
    out["window"] = None if window is None else [window[0].isoformat(), window[1].isoformat()]
    out["temporal_threshold"] = _bits(threshold)
    return out


def seeds():
    t = {"y": 2024, "mo": 1, "d": 1, "tz": "utc"}
    u = {"y": 2024, "mo": 12, "d": 31, "tz": "utc"}
    pool = [
        {
            "id": f"u{i}",
            "similarity": {"f64": _f64_bits(0.5 + (i % 5) / 10)},
            "mentioned_at": {"y": 2024, "mo": 1 + i, "d": 3, "tz": "utc"},
        }
        for i in range(12)
    ]
    return [
        (
            "recall.select_with_temporal_coverage",
            {"pool": pool, "start": t, "end": u, "limit": 10, "n_buckets": 8},
            "ok",
        ),
        (
            "recall.select_with_temporal_coverage",
            {"pool": pool[:3], "start": t, "end": u, "limit": 10, "n_buckets": 8},
            "ok",
        ),
        (
            "recall.select_with_temporal_coverage",
            {"pool": pool, "start": u, "end": t, "limit": 4, "n_buckets": 8},
            "ok",
        ),
        (
            "recall.select_with_temporal_coverage",
            {"pool": "x", "start": t, "end": u, "limit": 4, "n_buckets": 8},
            "OracleArgError",
        ),
        ("recall.arms", {"env": {"PATH": "/bin"}}, "OracleArgError"),
        (
            "recall.arms",
            {
                "dsn": None,
                "bank_id": "b",
                "fact_types": ["world", "observation"],
                "query_text": "what happened in May",
                "query_embedding": "[0.1, 0.2]",
                "limit": 300,
                "enable_text_search": True,
                "enable_graph": True,
                "window": ["2024-05-01T00:00:00", "2024-05-31T23:59:59.999999"],
            },
            "ok",
        ),
        (
            "recall.arms",
            {
                "dsn": None,
                "bank_id": "b",
                "fact_types": ["world", "observation"],
                "query_text": "graph",
                "query_embedding": "[0.1, 0.2]",
                "limit": 100,
                "enable_text_search": False,
                "enable_graph": True,
                "graph": "link_expansion",
                "graph_timeout": True,
            },
            "ok",
        ),
        ("recall.arms", {"dsn": None, "graph": "other"}, "OracleArgError"),
        ("recall.row_proximity", {"row": {"occurred_start": {"y": 2024, "mo": 5, "d": 3, "tz": "utc"},
                                          "occurred_end": {"y": 2024, "mo": 5, "d": 9, "tz": "utc"}}, "start": t, "end": u}, "ok"),
        ("recall.row_proximity", {"row": {"mentioned_at": {"y": 2025, "mo": 3, "d": 1, "tz": "utc"}}, "start": t, "end": u}, "ok"),
        ("recall.row_proximity", {"row": {}, "start": t, "end": u}, "ok"),
    ]
