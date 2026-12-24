"""decision.* oracle functions for internal/decision.

decision.run calls the original's client against the server at "url", which the Go test runs and which records what it
receives. Backoff sleeps are recorded instead of slept.
"""

import asyncio
import base64
import json
import types

from ns_config import _config_for
from oracle_fns import _arg, _hs, fn


def _model(a):
    dm, retry = _hs("engine.decision_model"), _hs("engine.remote_retry")
    return dm.DecisionModel(
        provider=_arg(a, "provider", str),
        api_key="key",
        model=_arg(a, "model", str),
        base_url=_arg(a, "url", str),
        timeout=20,
        max_concurrent=4,
        max_request_tokens=a.get("max_tokens"),
        retry_policy=retry.RetryPolicy(
            max_retries=_arg(a, "retries", int), initial_backoff=0.5, max_backoff=4.0, budget_seconds=1e9
        ),
        tokenizer=a.get("tokenizer"),
        vision=a.get("vision", False),
        max_questions=a.get("max_questions"),
    )


async def _recall(client, a):
    import numpy as np

    rr = _hs("engine.search.decision_reranker")
    embeddings = None
    if a.get("vectors") is not None:

        async def read():
            return {str(i): np.array(v, dtype=np.float32) for i, v in enumerate(a["vectors"]) if v is not None}

        embeddings = asyncio.create_task(read())
    rr.rerank_shared_context.set(a.get("shared"))
    rr.rerank_options.set(
        rr.DecisionRerankOptions(
            prune=a["prune"],
            dedup=a["dedup"],
            fact_types=a.get("kinds"),
            ids=[str(i) for i in range(len(a["docs"]))],
            embeddings=embeddings,
        )
    )
    return await rr.DecisionModelReranker(client).predict([(a["query"], d) for d in a["docs"]])


def _iso_time(v):
    from datetime import datetime

    return None if v is None else datetime.fromisoformat(v)


async def _triage(client, a):
    tr, cons, rm = _hs("engine.consolidation.triage"), _hs("engine.consolidation.consolidator"), _hs("engine.response_models")
    times = ("occurred_start", "occurred_end", "mentioned_at")
    memories = [m | {k: _iso_time(m[k]) for k in times} for m in a["memories"]]
    candidates = [[rm.MemoryFact(**(c | {"fact_type": "observation"})) for c in l] for l in a["candidates"]]
    found = await tr.triage_facts(memories, candidates, client, mission=a["mission"])
    updates = [cons._UpdateAction(**u) for u in a["updates"]]
    result = cons._BatchLLMResult(updates=updates, deletes=[cons._DeleteAction(**d) for d in a["deletes"]])
    cons._apply_triage(result, found, [c for l in candidates for c in l])
    return {
        "restates": list(found.restates.items()),
        "chatter": sorted(found.chatter),
        "updates": [[u.observation_id, u.text, u.source_fact_ids, u.reason] for u in result.updates],
    }


async def _run(client, a):
    iface = _hs("engine.decision_rerank_interface")
    op = _arg(a, "op", str)
    if op == "rank":
        return await client.rank(a["query"], a["docs"], prune=a["prune"], shortlist=a.get("shortlist"), min_keep=a["min_keep"])
    if op == "triage":
        return await _triage(client, a)
    if op == "recall":
        return await _recall(client, a)
    if op == "sufficient":
        pictures = [
            iface.EvidenceImage(label=p["label"], media_type=p["media_type"], data=base64.b64decode(p["data"]))
            for p in a.get("pictures") or []
        ]
        return await client.evidence_is_sufficient(a["query"], a["evidence"], pictures=pictures)
    return await client.could_change_page(a["query"], a["evidence"], a["memory"])


@fn("decision.run")
def _decision_run(a):
    dm, retry, cfg_mod = _hs("engine.decision_model"), _hs("engine.remote_retry"), _hs("config")
    sleeps, calls = [], []

    async def sleep(seconds):
        sleeps.append(round(seconds, 6))

    def record(**kw):
        e = kw["error"]
        calls.append(
            [kw["provider"], kw["model"], kw["scope"], json.dumps(kw["request"]), json.dumps(kw["response"]),
             kw["input_tokens"], type(e).__name__ if e else None]
        )

    patches = [
        (retry, "asyncio", types.SimpleNamespace(sleep=sleep)),
        (retry, "random", types.SimpleNamespace(uniform=lambda lo, hi: (lo + hi) / 2)),
        (dm, "record_decision_call", record),
        (cfg_mod, "_config_cache", _config_for({"HINDSIGHT_API_LLM_API_KEY": "k"} | (a.get("env") or {}))),
    ]
    saved = [(m, n, getattr(m, n)) for m, n, _ in patches]

    async def main():
        client = _model(a)
        out = []
        for _ in range(a.get("times", 1)):
            try:
                out.append({"value": await _run(client, a)})
            except Exception as e:
                out.append({"error": [type(e).__name__, str(e)]})
            # asyncio.gather leaves the other requests of a failed one running.
            while rest := asyncio.all_tasks() - {asyncio.current_task()}:
                await asyncio.gather(*rest, return_exceptions=True)
        await client._session.close()
        return out

    try:
        for m, n, v in patches:
            setattr(m, n, v)
        return {"results": asyncio.run(main()), "sleeps": sorted(sleeps), "calls": sorted(calls, key=json.dumps)}
    finally:
        for m, n, v in saved:
            setattr(m, n, v)


def seeds():
    base = {"provider": "typesafe", "model": "jev", "url": "http://127.0.0.1:9", "retries": 0}
    return [("decision.run", base | {"op": "sufficient", "query": "q", "evidence": "e"}, "ok")]
