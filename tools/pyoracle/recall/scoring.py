"""recall.* scoring, budget and time oracle functions, plus the pyfmt timedelta helpers (plan phase 3 P3.2).

Floats travel as {"f64": "<hex bits>"} both ways. Datetimes are oracle_fns component objects
({"y", "mo", "d", "h", "mi", "s", "us", "tz"}); a missing or null one is None. Ordered dicts travel
as [key, value] pairs. count_tokens/truncate_to_tokens are the server's own (o200k_base).
"""

import asyncio
import datetime as _dt
import types as _types

from oracle_fns import (
    OracleArgError,
    _arg,
    _datetime,
    _dt_out,
    _f64_bits,
    _float,
    _hs,
    fn,
)


def _bits(x):
    return None if x is None else {"f64": _f64_bits(x)}


def _opt_dt(a, key):
    v = a.get(key)
    return None if v is None else _datetime(v)


def _opt_float(a, key):
    v = a.get(key)
    return None if v is None else _float(v)


def _pairs(a, key):
    raw = _arg(a, key, list)
    if not all(isinstance(p, list) and len(p) == 2 and isinstance(p[0], str) for p in raw):
        raise OracleArgError(f"{key} must be [key, value] pairs")
    return {k: v for k, v in raw}


def _decay_args(a):
    return (
        _arg(a, "function", str, "linear"),
        _float(_arg(a, "linear_window_days", None, 365.0)),
        _float(_arg(a, "halflife_days", None, 90.0)),
    )


def _budget(a):
    b = _arg(a, "budget", str, None)
    return None if b is None else _hs("engine.response_models").Budget(b)


@fn("recall.compute_recency_decay")
def _compute_recency_decay(a):
    function, window, halflife = _decay_args(a)
    r = _hs("engine.search.reranking").compute_recency_decay(_float(_arg(a, "days_ago")), function, window, halflife)
    return _bits(r)


@fn("recall.spans_calendar_period")
def _spans_calendar_period(a):
    return _hs("engine.search.reranking")._spans_calendar_period(_datetime(_arg(a, "start")), _datetime(_arg(a, "end")))


@fn("recall.recency_for_unit")
def _recency_for_unit(a):
    function, window, halflife = _decay_args(a)
    r = _hs("engine.search.reranking")._recency_for_unit(
        _opt_dt(a, "occurred_start"),
        _opt_dt(a, "occurred_end"),
        _opt_dt(a, "mentioned_at"),
        _datetime(_arg(a, "now")),
        function,
        window,
        halflife,
    )
    return _bits(r)


def _scored(rows):
    types = _hs("engine.search.types")
    out = []
    for i, r in enumerate(rows):
        retrieval = types.RetrievalResult(
            id=str(i),
            text="t",
            fact_type="world",
            occurred_start=_opt_dt(r, "occurred_start"),
            occurred_end=_opt_dt(r, "occurred_end"),
            mentioned_at=_opt_dt(r, "mentioned_at"),
            temporal_proximity=_opt_float(r, "temporal_proximity"),
            proof_count=_arg(r, "proof_count", int, None),
        )
        candidate = types.MergedCandidate(
            retrieval=retrieval,
            rrf_score=_float(_arg(r, "rrf_score", None, 0.0)),
            source_ranks=_pairs(r, "source_ranks") if "source_ranks" in r else {},
        )
        ce = _float(_arg(r, "ce_norm", None, 0.0))
        out.append(
            types.ScoredResult(
                candidate=candidate,
                cross_encoder_score=ce,
                cross_encoder_score_normalized=ce,
                weight=_float(_arg(r, "weight", None, 0.0)),
            )
        )
    return out


def _scored_out(srs):
    return [
        {
            "id": sr.id,
            "ce_norm": _bits(sr.cross_encoder_score_normalized),
            "rrf_normalized": _bits(sr.rrf_normalized),
            "recency": _bits(sr.recency),
            "temporal": _bits(sr.temporal),
            "proof_norm": _bits(sr.proof_norm),
            "recency_boost": _bits(sr.recency_boost),
            "combined": _bits(sr.combined_score),
            "weight": _bits(sr.weight),
        }
        for sr in srs
    ]


@fn("recall.apply_combined_scoring")
def _apply_combined_scoring(a):
    rr = _hs("engine.search.reranking")
    function, window, halflife = _decay_args(a)
    srs = _scored(_arg(a, "results", list))
    rr.apply_combined_scoring(
        srs,
        now=_datetime(_arg(a, "now")),
        recency_alpha=_float(_arg(a, "recency_alpha", None, rr._RECENCY_ALPHA)),
        temporal_alpha=_float(_arg(a, "temporal_alpha", None, rr._TEMPORAL_ALPHA)),
        proof_count_alpha=_float(_arg(a, "proof_count_alpha", None, rr._PROOF_COUNT_ALPHA)),
        is_passthrough_reranker=_arg(a, "passthrough", bool, False),
        recency_decay_function=function,
        recency_decay_linear_window_days=window,
        recency_decay_halflife_days=halflife,
    )
    return _scored_out(srs)


@fn("recall.apply_post_rerank_boost")
def _apply_post_rerank_boost(a):
    srs = _scored(_arg(a, "results", list))
    token = _hs("engine.search.recall_boost").apply_post_rerank_boost(
        srs, _pairs(a, "boosts"), passthrough=_arg(a, "passthrough", bool)
    )
    return {"token": token, "weights": [_bits(sr.weight) for sr in srs]}


@fn("recall.rerank_scores")
def _rerank_scores(a):
    """CrossEncoderReranker._rerank on a stub encoder: scores, or a RerankTimeoutError carrying them."""
    rr = _hs("engine.search.reranking")
    ce_mod = _hs("engine.cross_encoder")
    types = _hs("engine.search.types")
    scores = [None if s is None else _float(s) for s in _arg(a, "scores", list)]
    timeout = _arg(a, "timeout", bool, False)

    class _Encoder:
        provider_name = "local"
        prunes_candidates = _arg(a, "prunes", bool, False)

        async def initialize(self):
            pass

        async def predict(self, pairs):
            if timeout:
                raise ce_mod.RerankTimeoutError(list(scores), timeout=1.0, model_name="stub")
            return list(scores)

    n = _arg(a, "n", int)
    candidates = [
        types.MergedCandidate(
            retrieval=types.RetrievalResult(id=str(i), text="t", fact_type="world"), rrf_score=1.0 / (i + 1)
        )
        for i in range(n)
    ]
    reranker = rr.CrossEncoderReranker(cross_encoder=_Encoder())
    reranker._initialized = True
    result = asyncio.run(reranker.rerank("q", candidates))
    return [
        {
            "id": sr.id,
            "raw": _bits(sr.cross_encoder_score),
            "norm": _bits(sr.cross_encoder_score_normalized),
            "weight": _bits(sr.weight),
        }
        for sr in result.results
    ]


def _count(text):
    return _hs("engine.memory_engine").count_tokens(text)


@fn("recall.select_facts_within_budget")
def _select_facts(a):
    sel = _hs("engine.fact_budget").select_facts_within_budget(
        fact_ids_ordered=_arg(a, "ids", list),
        text_by_id=_pairs(a, "texts"),
        max_tokens=_arg(a, "max_tokens", int),
        count_tokens=_count,
    )
    return {"ids": sel.ids, "total_tokens": sel.total_tokens, "truncated": sel.truncated}


@fn("recall.select_source_facts_within_budget")
def _select_source_facts(a):
    sel = _hs("engine.source_facts").select_source_facts_within_budget(
        source_ids_ordered=_arg(a, "source_ids", list),
        source_fact_ids_by_obs=_pairs(a, "by_obs"),
        text_by_id=_pairs(a, "texts"),
        max_total_tokens=_arg(a, "max_total_tokens", int),
        max_tokens_per_observation=_arg(a, "max_tokens_per_observation", int),
        count_tokens=_count,
    )
    return {"ids": sel.ids, "truncated": sel.truncated}


@fn("recall.resolve_thinking_budget")
def _resolve_thinking_budget(a):
    return _hs("engine.memory_engine")._resolve_thinking_budget(
        _arg(a, "config", dict), _budget(a), _arg(a, "max_tokens", int)
    )


@fn("recall.resolve_reranker_max_candidates")
def _resolve_reranker_max_candidates(a):
    cfg = _types.SimpleNamespace(
        reranker_max_candidates=_arg(a, "flat", int),
        reranker_max_candidates_low=_arg(a, "low", int),
        reranker_max_candidates_mid=_arg(a, "mid", int),
        reranker_max_candidates_high=_arg(a, "high", int),
    )
    return _hs("engine.memory_engine")._resolve_reranker_max_candidates(cfg, _budget(a))


@fn("recall.recall_scoring_now")
def _recall_scoring_now(a):
    """_recall_scoring_now with utcnow() pinned to args.utcnow."""
    me = _hs("engine.memory_engine")
    pinned = _datetime(_arg(a, "utcnow"))
    saved = me.utcnow
    me.utcnow = lambda: pinned
    try:
        return _dt_out(me._recall_scoring_now(_opt_dt(a, "question_date")))
    finally:
        me.utcnow = saved


@fn("recall.chunk_budget")
def _chunk_budget(a):
    """Recall step 5.5 (memory_engine.py:11190-11300) as written there: slot order, observation
    expansion and the chunk token budget. The step is inline in recall_async, so this is a copy of
    its statements with the store reads replaced by args.obs_chunks and args.chunks."""
    me = _hs("engine.memory_engine")
    top_scored = []
    for r in _arg(a, "top", list):
        top_scored.append(
            _types.SimpleNamespace(
                id=_arg(r, "id", str),
                retrieval=_types.SimpleNamespace(
                    chunk_id=_arg(r, "chunk_id", str, None),
                    fact_type=_arg(r, "fact_type", str),
                    source_memory_ids=_arg(r, "source_memory_ids", list, None),
                ),
            )
        )
    ordered_items = []
    seen_chunk_ids = set()
    observation_ids_ordered = []
    carried_sources = {}
    for sr in top_scored:
        chunk_id = sr.retrieval.chunk_id
        if chunk_id and chunk_id not in seen_chunk_ids:
            ordered_items.append(me._ChunkSlot(id=chunk_id, is_observation=False))
            seen_chunk_ids.add(chunk_id)
        elif not chunk_id and sr.retrieval.fact_type == "observation":
            ordered_items.append(me._ChunkSlot(id=sr.id, is_observation=True))
            observation_ids_ordered.append(sr.id)
            carried_sources[sr.id] = sr.retrieval.source_memory_ids

    obs_chunk_ids = {}
    for obs_id, cids in _pairs(a, "obs_chunks").items():
        for cid in cids:
            if cid not in seen_chunk_ids:
                obs_chunk_ids.setdefault(obs_id, []).append(cid)
                seen_chunk_ids.add(cid)

    chunk_ids_ordered = []
    for slot in ordered_items:
        if slot.is_observation:
            chunk_ids_ordered.extend(obs_chunk_ids.get(slot.id, []))
        else:
            chunk_ids_ordered.append(slot.id)

    chunks_dict = None
    total_chunk_tokens = 0
    max_chunk_tokens = _arg(a, "max_chunk_tokens", int)
    if chunk_ids_ordered:
        chunks_dict = {}
        chunks_lookup = {c[0]: {"chunk_text": c[1], "chunk_index": c[2]} for c in _arg(a, "chunks", list)}
        for chunk_id in chunk_ids_ordered:
            if chunk_id not in chunks_lookup:
                continue
            row = chunks_lookup[chunk_id]
            chunk_text = row["chunk_text"]
            chunk_tokens = me.count_tokens(chunk_text)
            if total_chunk_tokens + chunk_tokens > max_chunk_tokens:
                remaining_tokens = max_chunk_tokens - total_chunk_tokens
                if remaining_tokens > 0:
                    truncated_text = me.truncate_to_tokens(chunk_text, remaining_tokens).text
                    chunks_dict[chunk_id] = [truncated_text, row["chunk_index"], True]
                    total_chunk_tokens = max_chunk_tokens
                break
            else:
                chunks_dict[chunk_id] = [chunk_text, row["chunk_index"], False]
                total_chunk_tokens += chunk_tokens

    return {
        "observation_ids": observation_ids_ordered,
        "carried": [[k, v] for k, v in carried_sources.items()],
        "chunk_ids": chunk_ids_ordered,
        "chunks": None if chunks_dict is None else [[k, *v] for k, v in chunks_dict.items()],
        "total_tokens": total_chunk_tokens,
    }


@fn("pyfmt.datetime_sub")
def _datetime_sub(a):
    """a - b as a timedelta: its days/seconds/microseconds and total_seconds()."""
    d = _datetime(_arg(a, "a")) - _datetime(_arg(a, "b"))
    return {"days": d.days, "seconds": d.seconds, "us": d.microseconds, "total_seconds": _bits(d.total_seconds())}


@fn("pyfmt.timedelta_total_seconds")
def _timedelta_total_seconds(a):
    return _bits(_dt.timedelta(microseconds=_arg(a, "us", int)).total_seconds())


@fn("pyfmt.timedelta_div")
def _timedelta_div(a):
    """timedelta(microseconds=us) / n for an int n, as microseconds."""
    return (_dt.timedelta(microseconds=_arg(a, "us", int)) / _arg(a, "n", int)) // _dt.timedelta(microseconds=1)


@fn("pyfmt.repr_float_list")
def _repr_float_list(a):
    return str([_float(x) for x in _arg(a, "xs", list)])


def seeds():
    utc = {"y": 2024, "mo": 6, "d": 1, "tz": "utc"}
    year = {"occurred_start": {"y": 2015, "tz": "utc"}, "occurred_end": {"y": 2015, "mo": 12, "d": 31, "tz": "utc"}}
    return [
        ("recall.compute_recency_decay", {"days_ago": 182.5}, "ok"),
        ("recall.compute_recency_decay", {"days_ago": -92160, "function": "exponential", "halflife_days": 90}, "ok"),
        ("recall.compute_recency_decay", {"days_ago": 30, "function": "exponential", "halflife_days": 0}, "ok"),
        ("recall.compute_recency_decay", {"days_ago": 10, "function": "none"}, "ok"),
        ("recall.compute_recency_decay", {"days_ago": "x"}, "OracleArgError"),
        ("recall.spans_calendar_period", {"start": {"y": 2024, "tz": "utc"}, "end": {"y": 2025, "tz": "utc"}}, "ok"),
        ("recall.spans_calendar_period", {"start": {"y": 2015, "mo": 2}, "end": {"y": 2015, "mo": 2, "d": 28}}, "ok"),
        ("recall.spans_calendar_period", {"start": {"y": 2015, "tz": "utc"}, "end": {"y": 2015}}, "TypeError"),
        ("recall.recency_for_unit", dict(year, now=utc), "ok"),
        ("recall.recency_for_unit", {"mentioned_at": {"y": 2024, "mo": 5, "d": 30}, "now": utc}, "ok"),
        ("recall.recency_for_unit", {"now": utc}, "ok"),
        (
            "recall.apply_combined_scoring",
            {
                "results": [
                    dict(year, ce_norm=0.5, rrf_score=1 / 61),
                    {"ce_norm": 0.9, "rrf_score": 1 / 62, "temporal_proximity": 1.0, "proof_count": 3},
                ],
                "now": utc,
                "passthrough": True,
            },
            "ok",
        ),
        ("recall.apply_combined_scoring", {"results": [], "now": {"y": 2024}}, "ok"),
        (
            "recall.apply_post_rerank_boost",
            {"results": [{"weight": 0.5, "source_ranks": [["graph_rank", 2]]}], "boosts": [["graph", "high"]], "passthrough": False},
            "ok",
        ),
        ("recall.apply_post_rerank_boost", {"results": [], "boosts": [], "passthrough": True}, "ok"),
        ("recall.rerank_scores", {"scores": [2.0, -1.0, 0.0], "n": 3}, "ok"),
        ("recall.rerank_scores", {"scores": [1.0, 5.0, None, None], "n": 4, "timeout": True}, "ok"),
        ("recall.rerank_scores", {"scores": [0.5, 0.0, 0.2], "n": 3, "prunes": True}, "ok"),
        ("recall.select_facts_within_budget", {"ids": ["a", "b", "x"], "texts": [["a", "one two"], ["b", "three"]], "max_tokens": 2}, "ok"),
        ("recall.select_facts_within_budget", {"ids": ["a"], "texts": [["a", "one two three"]], "max_tokens": 1}, "ok"),
        (
            "recall.select_source_facts_within_budget",
            {
                "source_ids": ["s1", "s2"],
                "by_obs": [["o1", ["s1", "s2"]], ["o2", ["s2"]]],
                "texts": [["s1", "alpha beta"], ["s2", "gamma"]],
                "max_total_tokens": -1,
                "max_tokens_per_observation": 1,
            },
            "ok",
        ),
        ("recall.resolve_thinking_budget", {"config": {"recall_budget_function": "adaptive"}, "budget": "mid", "max_tokens": 4096}, "ok"),
        ("recall.resolve_thinking_budget", {"config": {}, "budget": None, "max_tokens": 1}, "ok"),
        ("recall.resolve_thinking_budget", {"config": {"recall_budget_fixed_mid": None}, "budget": "mid", "max_tokens": 1}, "TypeError"),
        ("recall.resolve_reranker_max_candidates", {"flat": 300, "low": 0, "mid": 50, "high": 0, "budget": "mid"}, "ok"),
        ("recall.recall_scoring_now", {"question_date": {"y": 2023, "mo": 5, "d": 30, "h": 21, "tz": "fixed:+08:00"}, "utcnow": utc}, "ok"),
        ("recall.recall_scoring_now", {"question_date": None, "utcnow": utc}, "ok"),
        (
            "recall.chunk_budget",
            {
                "top": [
                    {"id": "f1", "chunk_id": "c1", "fact_type": "world"},
                    {"id": "o1", "fact_type": "observation", "source_memory_ids": ["f1"]},
                    {"id": "f2", "chunk_id": "c1", "fact_type": "world"},
                ],
                "obs_chunks": [["o1", ["c1", "c2"]]],
                "chunks": [["c1", "one two three", 0], ["c2", "four five six", 1]],
                "max_chunk_tokens": 4,
            },
            "ok",
        ),
        ("pyfmt.datetime_sub", {"a": {"y": 9999, "mo": 12, "d": 31, "us": 999999}, "b": {"y": 1}}, "ok"),
        ("pyfmt.timedelta_total_seconds", {"us": 9007199254740993}, "ok"),
        ("pyfmt.timedelta_div", {"us": 3, "n": 2}, "ok"),
        ("pyfmt.timedelta_div", {"us": -5, "n": -2}, "ok"),
        ("pyfmt.timedelta_div", {"us": 1, "n": 0}, "ZeroDivisionError"),
        ("pyfmt.repr_float_list", {"xs": [0.1, -0.0, 1e22, {"f64": "7ff8000000000000"}]}, "ok"),
    ]
