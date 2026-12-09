"""Consolidation's recall (plan phase 3 P3.18).

recall.consolidation_call {} -> the keyword arguments of the recall_async call in
consolidator._find_related_observations, in source order: [{"name", "value": ast.unparse(value)}].

recall.consolidation_recall {"dsn", "env": {HINDSIGHT_API_*: str}, "now" (naive UTC ISO: the analyzer's
default reference date), "bank_id", "cases": [{"query", "embedding": "[...]" (vector text), "tags": [str]}]} runs consolidator._find_related_observations on
a MemoryEngine over dsn (mock LLM, an embeddings stub that is never called: the query vector is
passed in, the rrf passthrough reranker, the en/ru/de dateparser analyzer) under exactly env, once
per case. Each answer is {"window": [ISO, ISO] | null (the temporal arm's window), "settings":
{recall_budget, max_tokens, source_facts_max_tokens, source_facts_max_tokens_per_observation} as
the resolved config gives them, "results": [fact], "source_facts": [[id, fact]] | null,
"source_facts_truncated"}; a fact is the MemoryFact with floats as {"f64"} and metadata as
json.dumps.
"""

import ast
import contextlib
import datetime as _dt
import inspect
import json
import os

import temporal as _temporal
from oracle_fns import OracleArgError, _arg, _hs, fn

from .arms import _bits, _loop

_ENGINES = {}


def _recall_call():
    cons = _hs("engine.consolidation.consolidator")
    tree = ast.parse(inspect.getsource(cons._find_related_observations))
    for node in ast.walk(tree):
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and node.func.attr == "recall_async":
            return node
    raise RuntimeError("no recall_async call in _find_related_observations")


@fn("recall.consolidation_call")
def _consolidation_call(a):
    return [{"name": k.arg, "value": ast.unparse(k.value)} for k in _recall_call().keywords]


@contextlib.contextmanager
def _env(env):
    cfg = _hs("config")
    saved = {k: v for k, v in os.environ.items() if k.startswith("HINDSIGHT_API_")}
    for k in saved:
        del os.environ[k]
    os.environ.update(env)
    cfg.clear_config_cache()
    try:
        yield
    finally:
        for k in [k for k in os.environ if k.startswith("HINDSIGHT_API_")]:
            del os.environ[k]
        os.environ.update(saved)
        cfg.clear_config_cache()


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
            raise RuntimeError("the consolidation oracle passes the query vector; nothing may embed")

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


def _fact(f):
    d = f.model_dump()
    out = {}
    for k, v in d.items():
        if k == "scores":
            v = None if v is None else {sk: _bits(sv) if isinstance(sv, float) else sv for sk, sv in v.items()}
        elif k == "metadata":
            v = None if v is None else json.dumps(v)
        out[k] = v
    return out


async def _run(a, env_key):
    from hindsight_api.models import RequestContext

    retrieval = _hs("engine.search.retrieval")
    qa = _hs("engine.query_analyzer")
    now = _dt.datetime.fromisoformat(_arg(a, "now", str))
    cons = _hs("engine.consolidation.consolidator")
    eng = await _engine(_arg(a, "dsn", str), env_key)
    bank_id = _arg(a, "bank_id", str)
    rc = RequestContext(internal=True)
    full = await eng._config_resolver.resolve_full_config(bank_id, rc)
    settings = {
        "recall_budget": full.consolidation_recall_budget,
        "max_tokens": full.consolidation_max_tokens,
        "source_facts_max_tokens": full.consolidation_source_facts_max_tokens,
        "source_facts_max_tokens_per_observation": full.consolidation_source_facts_max_tokens_per_observation,
    }
    original = retrieval.resolve_temporal_constraint
    original_ref = qa.default_reference_date
    windows = []

    async def _recording(*args, **kw):
        w = await original(*args, **kw)
        windows.append(w)
        return w

    retrieval.resolve_temporal_constraint = _recording
    qa.default_reference_date = lambda: now
    out = []
    try:
        for c in _arg(a, "cases", list):
            windows.clear()
            res = await cons._find_related_observations(
                eng,
                bank_id,
                _arg(c, "query", str),
                rc,
                tags=_arg(c, "tags", list),
                query_embedding=json.loads(_arg(c, "embedding", str)),
            )
            w = windows[0] if windows else None
            out.append(
                {
                    "window": None if w is None else [w[0].isoformat(), w[1].isoformat()],
                    "settings": settings,
                    "results": [_fact(f) for f in res.results],
                    "source_facts": None
                    if res.source_facts is None
                    else [[k, _fact(v)] for k, v in res.source_facts.items()],
                    "source_facts_truncated": res.source_facts_truncated,
                }
            )
    finally:
        retrieval.resolve_temporal_constraint = original
        qa.default_reference_date = original_ref
    return out


@fn("recall.consolidation_recall")
def _consolidation_recall(a):
    env = _arg(a, "env", dict, {})
    if not all(k.startswith("HINDSIGHT_API_") and isinstance(v, str) for k, v in env.items()):
        raise OracleArgError("env must map HINDSIGHT_API_* names to str")
    with _env(env):
        return _loop().run_until_complete(_run(a, tuple(sorted(env.items()))))


def seeds():
    return [
        ("recall.consolidation_call", {}, "ok"),
        ("recall.consolidation_recall", {"env": {"PATH": "/bin"}}, "OracleArgError"),
    ]
