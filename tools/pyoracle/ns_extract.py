"""extract.* oracle functions (plan phase 2, P2.19): the extraction reply parse and the fact
post-processing of engine/retain/fact_extraction.py.

extract.parse_facts runs the per-fact loop of _extract_facts_from_chunk itself: the loop is lifted
out of the function's source by AST and compiled in the module's globals, so the oracle is the
original code with no prompt, LLM call or retry loop around it. extract.assemble runs the real
extract_facts_from_contents with extract_facts_from_text replaced by the given per-content results.
Datetimes in results are {"iso", "zone", "fold"} ("zone" is the ZoneInfo key, else null).
"""

import ast
import asyncio
import inspect
import json
import logging
import types

from oracle_fns import OracleArgError, _arg, _datetime, _hs, fn


def _fx():
    return _hs("engine.retain.fact_extraction")


def _opt_dt(v):
    return None if v is None else _datetime(v)


def _dt(d):
    if d is None:
        return None
    return {"iso": d.isoformat(), "zone": getattr(d.tzinfo, "key", None), "fold": d.fold}


_LENIENT = None


def _lenient():
    """The `for i, llm_fact in enumerate(raw_facts)` loop of _extract_facts_from_chunk as a function."""
    global _LENIENT
    if _LENIENT is not None:
        return _LENIENT
    fx = _fx()
    src = inspect.getsource(fx._extract_facts_from_chunk)
    tree = ast.parse(src)
    loops = [
        n
        for n in ast.walk(tree)
        if isinstance(n, ast.For)
        and isinstance(n.iter, ast.Call)
        and getattr(n.iter.func, "id", None) == "enumerate"
        and [getattr(a, "id", None) for a in n.iter.args] == ["raw_facts"]
    ]
    if len(loops) != 1:
        raise RuntimeError(f"expected one raw_facts loop, found {len(loops)}")
    wrapper = ast.parse(
        "def _lenient_parse(raw_facts, extraction_mode, extract_causal_links, event_date, config, logger, expected_fact_keys):\n"
        "    chunk_facts = []\n"
        "    has_malformed_facts = False\n"
        "    drifted_keys = set()\n"
        "    unreadable_facts = 0\n"
        "    return chunk_facts, has_malformed_facts, drifted_keys, unreadable_facts\n"
    )
    body = wrapper.body[0].body
    body.insert(4, loops[0])
    ast.fix_missing_locations(wrapper)
    g = dict(vars(fx))
    exec(compile(wrapper, inspect.getsourcefile(fx), "exec"), g)
    _LENIENT = g["_lenient_parse"]
    return _LENIENT


_QUIET = logging.getLogger("hsoracle.extract")
_QUIET.disabled = True


def _labels_config(a):
    return types.SimpleNamespace(
        entity_labels=_arg(a, "entity_labels", None, None),
        entities_allow_free_form=_arg(a, "free_form", bool, True),
    )


@fn("extract.parse_facts")
def _parse_facts(a):
    """The lenient parse of one reply's facts list, given as JSON text (raw_facts_json)."""
    raw = json.loads(_arg(a, "raw_facts_json", str))
    if not isinstance(raw, list):
        raise OracleArgError("raw_facts_json must be a list")
    facts, malformed, drifted, unreadable = _lenient()(
        raw,
        _arg(a, "mode", str, "concise"),
        _arg(a, "causal", bool, True),
        _opt_dt(_arg(a, "event_date", None, None)),
        _labels_config(a),
        _QUIET,
        _arg(a, "expected_keys", list, []),
    )
    return {"facts": [f.model_dump() for f in facts], "malformed": malformed, "drifted": sorted(drifted),
            "unreadable": unreadable}


def _content(c):
    rt = _hs("engine.retain.types")
    if not isinstance(c, dict):
        raise OracleArgError("content must be an object")
    return rt.RetainContent(
        content=c.get("content", ""),
        context=c.get("context", ""),
        event_date=_opt_dt(c.get("event_date")),
        metadata=c.get("metadata", {}),
        tags=c.get("tags", []),
        observation_scopes=c.get("observation_scopes"),
    )


def _extracted(f):
    return {
        "fact_text": f.fact_text,
        "fact_type": f.fact_type,
        "entities": f.entities,
        "occurred_start": _dt(f.occurred_start),
        "occurred_end": _dt(f.occurred_end),
        "where": f.where,
        "causal_relations": [{"relation_type": r.relation_type, "target_fact_index": r.target_fact_index} for r in f.causal_relations],
        "content_index": f.content_index,
        "chunk_index": f.chunk_index,
        "context": f.context,
        "mentioned_at": _dt(f.mentioned_at),
        "metadata": f.metadata,
        "tags": f.tags,
        "attachment_ids": f.attachment_ids,
        "observation_scopes": f.observation_scopes,
    }


def _result(res):
    return {
        "facts": [_extracted(f) for f in res.facts],
        "chunks": [
            {"chunk_text": c.chunk_text, "fact_count": c.fact_count, "content_index": c.content_index, "chunk_index": c.chunk_index}
            for c in res.chunks
        ],
    }


def _assemble_config(a):
    return types.SimpleNamespace(
        retain_extraction_mode=_arg(a, "mode", str, "concise"),
        retain_batch_enabled=False,
        retain_chunking="fixed",
        entity_labels=_arg(a, "entity_labels", None, None),
        default_observation_scopes=_arg(a, "default_observation_scopes", None, None),
        default_timezone=_arg(a, "default_timezone", str, None),
        retain_chunk_size=_arg(a, "chunk_size", int, 3000),
        retain_structured_chunk_size=_arg(a, "structured_chunk_size", int, None),
        retain_max_attachments_per_chunk=_arg(a, "max_attachments_per_chunk", int, None),
    )


@fn("extract.assemble")
def _assemble(a):
    """extract_facts_from_contents over given per-content results {facts: [Fact fields], chunks: [[text, count]]}."""
    fx = _fx()
    contents = [_content(c) for c in _arg(a, "contents", list)]
    results = _arg(a, "results", list)
    if len(results) != len(contents):
        raise OracleArgError("one result per content")
    queue = []
    for r in results:
        facts = [fx.Fact.model_validate(f) for f in r["facts"]]
        chunks = [(c[0], c[1]) for c in r["chunks"]]
        queue.append((facts, chunks, _hs("engine.response_models").TokenUsage()))

    async def fake_extract(**kw):
        return queue.pop(0)

    saved = (fx.extract_facts_from_text, fx._build_extraction_prompt_and_schema)
    fx.extract_facts_from_text = fake_extract
    fx._build_extraction_prompt_and_schema = lambda config: None
    try:
        res = asyncio.run(fx.extract_facts_from_contents(contents, None, _assemble_config(a)))
    finally:
        fx.extract_facts_from_text, fx._build_extraction_prompt_and_schema = saved
    return _result(res)


@fn("extract.extract_chunks")
def _extract_chunks(a):
    """chunks mode: extract_facts_from_contents with retain_extraction_mode="chunks" (no LLM)."""
    cfg = _assemble_config(a)
    cfg.retain_extraction_mode = "chunks"
    contents = [_content(c) for c in _arg(a, "contents", list)]
    return _result(asyncio.run(_fx().extract_facts_from_contents(contents, None, cfg)))


@fn("extract.chunk_neighbours")
def _chunk_neighbours(a):
    """_chunk_neighbours under o200k_base: [before, after] per chunk."""
    out = _fx()._chunk_neighbours(_arg(a, "limit", int), _arg(a, "chunks", list), _arg(a, "before", str), _arg(a, "after", str))
    return [[n.before, n.after] for n in out]


@fn("extract.attachment_ids_for")
def _attachment_ids_for(a):
    fx = _fx()
    fact = fx.Fact(fact="f", fact_type="world", from_attachments=_arg(a, "from_attachments", list, None))
    return fx._attachment_ids_for(fact, _arg(a, "chunk_text", str))


def seeds():
    out = []

    def add(name, args, expect="ok"):
        out.append((name, args, expect))

    ed = "2024-06-05T10:00:00+02:00"
    facts = [
        {"what": "Alice hiked", "when": "yesterday", "where": "N/A", "who": "Alice", "why": "fun", "fact_kind": "event",
         "fact_type": "world", "entities": ["Alice", {"text": "Bob"}, 2026, 1.5, True, None], "causal_relations": None},
        {"what": "She got tired", "fact_kind": "event", "occurred_start": "2024-06-04", "fact_type": "assistant",
         "causal_relations": [{"target_index": 0, "relation_type": "caused_by"}, {"target_index": 1, "relation_type": "caused_by"},
                              {"target_index": True, "relation_type": "caused_by"}, {"target_index": 0.0, "relation_type": "caused_by"}]},
        {"factual_core": "old format", "fact_kind": "other", "from_attachments": [1, True, "2", 3]},
        {"text": "n/a"},
        {"what": "", "when": "now"},
        {"wat": "drifted", "fakt": 1},
        "not a dict",
        {"what": "tonight we eat", "fact_kind": "event", "fact_type": "x", "occurred_end": "2024-06-06"},
    ]
    add("extract.parse_facts", {"raw_facts_json": json.dumps(facts), "event_date": ed})
    add("extract.parse_facts", {"raw_facts_json": json.dumps(facts), "mode": "verbatim", "causal": False})
    add("extract.parse_facts", {"raw_facts_json": json.dumps(facts), "free_form": False})
    add("extract.parse_facts", {"raw_facts_json": json.dumps([{"what": 5}]),}, "TypeError")
    add("extract.parse_facts", {"raw_facts_json": json.dumps([{"what": "a", "why": ["x"]}])}, "TypeError")
    add("extract.parse_facts", {"raw_facts_json": json.dumps([{"what": "a"}, {"what": "b", "causal_relations": [{"target_index": "0", "relation_type": "caused_by"}]}])}, "TypeError")
    add("extract.parse_facts", {"raw_facts_json": json.dumps([{"what": "a", "causal_relations": 7}])}, "TypeError")
    add("extract.parse_facts", {"raw_facts_json": json.dumps([{"what": "a", "occurred_start": 5, "fact_kind": "event"}])})
    labels = [
        {"key": "topic", "type": "value", "tag": True, "values": [{"value": "empathy"}, {"value": "Focus"}]},
        {"key": "mood", "type": "text"},
        {"key": "person", "type": "map", "fields": {"name": {"type": "text"}, "address": {"type": "map", "fields": {"city": {"type": "text"}}},
                                                   "skills": {"type": "multi-values"}}},
    ]
    lf = [
        {"what": "x", "entities": ["Alice", "topic:empathy"], "labels": {"topic": ["empathy", "Focus", "bogus", " ", "none"], "mood": "Calm ",
                                                                         "person": [{"name": "Bob", "address": {"city": "Rome"}, "skills": ["a", "N/A"]}, "x"]}},
        {"what": "y", "entities": "ab", "labels": {"topic": "empathy"}},
        {"what": "z", "labels": ["topic"]},
    ]
    add("extract.parse_facts", {"raw_facts_json": json.dumps(lf[:1] + lf[2:]), "entity_labels": labels})
    add("extract.parse_facts", {"raw_facts_json": json.dumps(lf[:1] + lf[2:]), "entity_labels": {"attributes": labels}, "free_form": False})
    add("extract.parse_facts", {"raw_facts_json": json.dumps(lf[1:2]), "entity_labels": labels}, "AttributeError")

    contents = [
        {"content": "c0", "context": "ctx", "event_date": ed, "metadata": {"k": "v"}, "tags": ["a"], "observation_scopes": None},
        {"content": "c1", "event_date": "2024-06-05T10:00:00", "tags": ["topic:empathy"], "observation_scopes": "shared"},
        {"content": "c2", "event_date": None},
    ]
    fact = lambda t, **kw: {"fact": t, "fact_type": "world", **kw}  # noqa: E731
    results = [
        {"facts": [fact("a", occurred_start="2024-06-04T09:00:00", occurred_end="2024-06-04T09:00:00Z", entities=["topic:empathy", "Bob"]),
                   fact("b", causal_relations=[{"target_fact_index": 0, "relation_type": "caused_by"}, {"target_fact_index": 3, "relation_type": "caused_by"}]),
                   fact("c", occurred_start="0001-01-01", from_attachments=[1, 2, 2])],
         "chunks": [["chunk A ⟦hs-att:0123456789ab⟧", 2], ["chunk B", 1]]},
        {"facts": [fact("d", occurred_start="2024-W10-3T24:00", entities=["topic:empathy"])], "chunks": [["chunk C", 1], ["empty", 0]]},
        {"facts": [], "chunks": []},
    ]
    for mode in ("concise", "verbatim"):
        add("extract.assemble", {"contents": contents, "results": results, "mode": mode, "entity_labels": labels,
                                 "default_observation_scopes": "per_tag", "default_timezone": "Europe/Berlin"})
    add("extract.assemble", {"contents": contents, "results": results})
    add("extract.extract_chunks", {"contents": contents + [{"content": "x " * 40 + "⟦hs-att:0123456789ab⟧ y", "event_date": ed}], "chunk_size": 30})
    for nums in ([1, 2, 3], [2, 2, 0, -1, True], []):
        add("extract.attachment_ids_for", {"from_attachments": nums, "chunk_text": "⟦hs-att:0123456789ab⟧ ⟦hs-att:ba9876543210⟧"})
    chunks = ["Alice moved to Berlin last year.", "She works at a bakery.", "Bob visited in May."]
    add("extract.chunk_neighbours", {"limit": 3, "chunks": chunks, "before": "Earlier text.", "after": ""})
    add("extract.chunk_neighbours", {"limit": 0, "chunks": chunks[:1], "before": "", "after": "Later."})
    return out
