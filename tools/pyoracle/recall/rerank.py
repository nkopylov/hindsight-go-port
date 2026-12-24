"""recall.rerank_* oracle functions: CrossEncoderReranker.rerank on stub cross-encoders (plan phase 3 P3.23).

rerank_doc_text returns the (query, document) pairs the model's _predict receives, after the base class
cuts each document to max_tokens_per_candidate tokens of the configured encoding. rerank_wrapper returns
the ordered results and the provider the RerankResult names. Floats travel as {"f64": "<hex bits>"}.
"""

import asyncio

from oracle_fns import _arg, _datetime, _f64_bits, _float, _hs, fn


def _bits(x):
    return None if x is None else {"f64": _f64_bits(x)}


def _opt_dt(c, key):
    v = c.get(key)
    return None if v is None else _datetime(v)


def _candidates(raw):
    types = _hs("engine.search.types")
    out = []
    for i, c in enumerate(raw):
        out.append(
            types.MergedCandidate(
                retrieval=types.RetrievalResult(
                    id=_arg(c, "id", str, str(i)),
                    text=_arg(c, "text", str, "t"),
                    fact_type=_arg(c, "fact_type", str, "world"),
                    context=c.get("context"),
                    occurred_start=_opt_dt(c, "occurred_start"),
                    mentioned_at=_opt_dt(c, "mentioned_at"),
                ),
                rrf_score=1.0 / (i + 1),
            )
        )
    return out


def _run(encoder, query, candidates):
    reranker = _hs("engine.search.reranking").CrossEncoderReranker(cross_encoder=encoder)
    reranker._initialized = True
    return asyncio.run(reranker.rerank(query, candidates))


@fn("recall.rerank_doc_text")
def _rerank_doc_text(a):
    ce = _hs("engine.cross_encoder")
    seen = []

    class _Capture(ce.RRFPassthroughCrossEncoder):
        async def _predict(self, pairs):
            seen.append([list(p) for p in pairs])
            return await super()._predict(pairs)

    encoder = _Capture()
    encoder.max_tokens_per_candidate = _arg(a, "max_tokens", int, None)
    result = _run(encoder, _arg(a, "query", str), _candidates(_arg(a, "candidates", list)))
    return {"pairs": seen[0] if seen else None, "provider": result.provider_name, "ids": [sr.id for sr in result.results]}


@fn("recall.rerank_decision")
def _rerank_decision(a):
    """The shared state and the documents a decision model is asked about, and the order of the answers."""
    dr = _hs("engine.search.decision_reranker")
    seen = {}

    class _Capture(dr.DecisionModelReranker):
        async def _predict(self, pairs):
            o = dr.rerank_options.get()
            seen.update(shared=dr.rerank_shared_context.get(), docs=[d for _, d in pairs], kinds=o.fact_types)
            return [(i % 3) / 2 for i in range(len(pairs))]

    reranker = _hs("engine.search.reranking").CrossEncoderReranker(cross_encoder=_Capture(None))
    reranker._initialized = True
    result = asyncio.run(
        reranker.rerank(
            _arg(a, "query", str),
            _candidates(_arg(a, "candidates", list)),
            now=_datetime(a["now"]),
            prune=_arg(a, "prune", bool),
            dedup=_arg(a, "dedup", bool),
        )
    )
    return {**seen, "provider": result.provider_name, "ids": [sr.id for sr in result.results]}


@fn("recall.rerank_wrapper")
def _rerank_wrapper(a):
    ce = _hs("engine.cross_encoder")
    scores = [None if s is None else _float(s) for s in _arg(a, "scores", list)]
    timeout = _arg(a, "timeout", bool, False)
    served = _arg(a, "served", str, None)

    class _Encoder(ce.CrossEncoderModel):
        traces_calls = False
        prunes_candidates = _arg(a, "prunes", bool, False)
        provider_name = _arg(a, "provider", str, "stub")

        async def initialize(self):
            pass

        async def _predict(self, pairs):
            if served is not None:
                ce._served_provider.set(served)
            if timeout:
                raise ce.RerankTimeoutError(list(scores), timeout=1.0, model_name="stub")
            return list(scores)

    result = _run(_Encoder(), "q", _candidates([{} for _ in range(_arg(a, "n", int))]))
    return {
        "provider": result.provider_name,
        "results": [
            {
                "id": sr.id,
                "raw": _bits(sr.cross_encoder_score),
                "norm": _bits(sr.cross_encoder_score_normalized),
                "weight": _bits(sr.weight),
            }
            for sr in result.results
        ],
    }


def seeds():
    at = {"y": 2023, "mo": 5, "d": 8, "h": 13, "tz": "utc"}
    return [
        ("recall.rerank_doc_text", {"query": "q", "candidates": []}, "ok"),
        (
            "recall.rerank_doc_text",
            {"query": "q", "candidates": [{"text": "hi", "context": "chat", "occurred_start": at}, {"text": "x", "context": ""}]},
            "ok",
        ),
        ("recall.rerank_doc_text", {"query": "q", "candidates": [{"text": "one two three four"}], "max_tokens": 2}, "ok"),
        ("recall.rerank_doc_text", {"query": "q", "candidates": [{"text": "one", "mentioned_at": at}], "max_tokens": -1}, "ok"),
        ("recall.rerank_wrapper", {"scores": [0.5, 0.5], "n": 2, "provider": "rrf"}, "ok"),
        ("recall.rerank_wrapper", {"scores": [2.0, -1.0, 0.0], "n": 3, "served": "cohere"}, "ok"),
        ("recall.rerank_wrapper", {"scores": [0.4, None, 0.9], "n": 3, "timeout": True}, "ok"),
        ("recall.rerank_wrapper", {"scores": [0.5, 0.0, 0.2], "n": 3, "prunes": True}, "ok"),
        ("recall.rerank_wrapper", {"scores": [], "n": 0, "provider": "rrf", "served": "x"}, "ok"),
    ]
