"""recall.* fusion and strategy-boost oracle functions (plan phase 3 P3.1).

Floats travel as {"f64": "<hex bits>"} both ways. A retrieval row is {"id", "similarity"?, "bm25_score"?,
"activation"?, "temporal_proximity"?};
its text is "<arm>:<index>" so the caller can tell which row fusion kept. Ordered dicts travel as
[key, value] pairs.
"""

from oracle_fns import OracleArgError, _arg, _f64_bits, _float, _hs, fn


def _bits(x):
    return None if x is None else {"f64": _f64_bits(x)}


def _opt_float(row, key):
    return _float(row[key]) if row.get(key) is not None else None


def _rows(a):
    types = _hs("engine.search.types")
    lists = _arg(a, "lists", list)
    out = []
    for arm, rows in enumerate(lists):
        if not isinstance(rows, list):
            raise OracleArgError("lists must hold lists")
        out.append(
            [
                types.RetrievalResult(
                    id=_arg(r, "id", str),
                    text=f"{arm}:{i}",
                    fact_type="world",
                    similarity=_opt_float(r, "similarity"),
                    bm25_score=_opt_float(r, "bm25_score"),
                    activation=_opt_float(r, "activation"),
                    temporal_proximity=_opt_float(r, "temporal_proximity"),
                )
                for i, r in enumerate(rows)
            ]
        )
    return out


def _merged(mcs):
    return [
        {
            "id": mc.id,
            "text": mc.retrieval.text,
            "rrf_score": _bits(mc.rrf_score),
            "rrf_rank": mc.rrf_rank,
            "source_ranks": [[k, v] for k, v in mc.source_ranks.items()],
            "semantic": _bits(mc.arm_scores.semantic),
            "keyword": _bits(mc.arm_scores.keyword),
            "fields": [_bits(getattr(mc.retrieval, k)) for k in ("similarity", "bm25_score", "activation", "temporal_proximity")],
        }
        for mc in mcs
    ]


def _pairs(a, key):
    raw = _arg(a, key, list)
    if not all(isinstance(p, list) and len(p) == 2 and isinstance(p[0], str) for p in raw):
        raise OracleArgError(f"{key} must be [key, value] pairs")
    return {k: v for k, v in raw}


def _candidate(c):
    types = _hs("engine.search.types")
    return types.MergedCandidate(
        retrieval=types.RetrievalResult(id=_arg(c, "id", str), text="t", fact_type="world"),
        rrf_score=_float(_arg(c, "rrf_score")),
        source_ranks=_pairs(c, "source_ranks"),
    )


@fn("recall.reciprocal_rank_fusion")
def _rrf(a):
    return _merged(_hs("engine.search.fusion").reciprocal_rank_fusion(_rows(a), k=_arg(a, "k", int, 60)))


@fn("recall.interleave_fusion")
def _interleave(a):
    return _merged(_hs("engine.search.fusion").interleave_fusion(_rows(a)))


@fn("recall.cap_per_source")
def _cap(a):
    types = _hs("engine.search.types")
    results = [types.RetrievalResult(id=str(i), text="t", fact_type="world") for i in range(_arg(a, "n", int))]
    capped = _hs("engine.search.fusion").cap_per_source(results, _arg(a, "cap", int))
    return {"ids": [r.id for r in capped], "same": capped is results}


@fn("recall.boosted_rrf_score")
def _boosted(a):
    rb = _hs("engine.search.recall_boost")
    return _bits(rb.boosted_rrf_score(_candidate(a), _pairs(a, "boosts"), k=_arg(a, "k", int, 60)))


@fn("recall.additive_strategy_boost")
def _additive(a):
    rb = _hs("engine.search.recall_boost")
    return _bits(rb.additive_strategy_boost(_pairs(a, "source_ranks"), _pairs(a, "boosts")))


@fn("recall.trim_merged_candidates")
def _trim(a):
    rb = _hs("engine.search.recall_boost")
    cands = [_candidate(c) for c in _arg(a, "candidates", list)]
    t = rb.trim_merged_candidates(cands, _arg(a, "max_candidates", int), _pairs(a, "boosts"))
    return {
        "kept": [mc.id for mc in t.kept],
        "dropped": t.dropped,
        "after": [mc.id for mc in cands],
        "same": t.kept is cands,
    }


@fn("recall.parse_strategy_boosts")
def _parse(a):
    return [[k, v] for k, v in _hs("config")._parse_strategy_boosts(_arg(a, "raw", str, None)).items()]


def seeds():
    row = {"id": "a", "similarity": {"f64": "3fe0000000000000"}}
    return [
        ("recall.reciprocal_rank_fusion", {"lists": [[row, {"id": "b"}], [], [{"id": "b"}, row, {"id": "a"}]]}, "ok"),
        ("recall.reciprocal_rank_fusion", {"lists": [[], [], [], [], [{"id": "x"}]], "k": 1}, "ok"),
        ("recall.reciprocal_rank_fusion", {"lists": [[{"id": 1}]]}, "OracleArgError"),
        ("recall.interleave_fusion", {"lists": [[row, {"id": "s2"}], [{"id": "b1"}, row]]}, "ok"),
        ("recall.interleave_fusion", {"lists": []}, "ok"),
        ("recall.cap_per_source", {"n": 5, "cap": 2}, "ok"),
        ("recall.cap_per_source", {"n": 5, "cap": -1}, "ok"),
        (
            "recall.boosted_rrf_score",
            {"id": "x", "rrf_score": 0.5, "source_ranks": [["graph_rank", 8]], "boosts": [["graph", "high"]]},
            "ok",
        ),
        ("recall.boosted_rrf_score", {"id": "x", "rrf_score": 0.5, "source_ranks": [["graph_rank", 8]], "boosts": [["graph", "huge"]]}, "KeyError"),
        ("recall.additive_strategy_boost", {"source_ranks": [["temporal_rank", 9]], "boosts": [["temporal", "low"]]}, "ok"),
        ("recall.additive_strategy_boost", {"source_ranks": "x", "boosts": []}, "OracleArgError"),
        (
            "recall.trim_merged_candidates",
            {
                "candidates": [
                    {"id": "s1", "rrf_score": 1 / 61, "source_ranks": [["semantic_rank", 1]]},
                    {"id": "g3", "rrf_score": 1 / 63, "source_ranks": [["graph_rank", 3]]},
                    {"id": "s2", "rrf_score": 1 / 62, "source_ranks": [["semantic_rank", 2]]},
                ],
                "max_candidates": 2,
                "boosts": [["graph", "high"]],
            },
            "ok",
        ),
        ("recall.trim_merged_candidates", {"candidates": [], "max_candidates": 0, "boosts": []}, "ok"),
        ("recall.parse_strategy_boosts", {"raw": " GRAPH : HIGH , BM25:Low ,graph:,x:y"}, "ok"),
        ("recall.parse_strategy_boosts", {"raw": None}, "ok"),
        ("recall.parse_strategy_boosts", {"raw": 3}, "OracleArgError"),
    ]
