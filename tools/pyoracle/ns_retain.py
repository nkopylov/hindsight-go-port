"""retain.*, llm.*, difflib.* and defense.* oracle functions (plan phase 2, P2.5; G2.2 targets).

One entry point per G2.2 function. Arguments are plain JSON; a datetime is an ISO string (read by
datetime.fromisoformat) or the component object of oracle_fns._datetime, a zone is a tz spec of
oracle_fns._tz. Functions that need a resolved config take "env" (HindsightConfig.from_env under
exactly that environment). Async functions run against fakes that record what they were asked.
"""

import asyncio
import contextlib
import datetime as _dt
import difflib
import json
import sys
import types
from array import array

from ns_config import _config_for, _seeded
from oracle_fns import OracleArgError, _arg, _datetime, _float, _hs, _tok_text, _tz, fn


def _fx():
    return _hs("engine.retain.fact_extraction")


def _orc():
    return _hs("engine.retain.orchestrator")


def _me():
    return _hs("engine.memory_engine")


def _links():
    return _hs("engine.memories.pg.links")


def _er():
    return _hs("engine.memories.pg.entity_resolver")


def _opt_dt(v):
    if v is None:
        return None
    return _datetime(v)


def _zone(a, key="default_tz"):
    spec = _arg(a, key, str, "utc")
    tz = _tz(spec)
    if tz is None:
        raise OracleArgError(f"{key} must name a zone")
    return tz


@contextlib.contextmanager
def _global_config(env):
    cfg_mod = _hs("config")
    saved = cfg_mod._config_cache
    cfg_mod._config_cache = _config_for(env)
    try:
        yield
    finally:
        cfg_mod._config_cache = saved


# ---- llm / difflib / defense -------------------------------------------------------------


@fn("llm.sanitize_value")
def _sanitize_value(a):
    """sanitize_value of "value", or of json.loads("json_text") (escapes may carry lone surrogates)."""
    text = _arg(a, "json_text", str, None)
    value = json.loads(text) if text is not None else _arg(a, "value", None, None)
    return _hs("engine.llm_wrapper").sanitize_value(value)


@fn("llm.parse_llm_json")
def _parse_llm_json(a):
    return _hs("engine.llm_wrapper").parse_llm_json(_arg(a, "raw", str))


@fn("difflib.ratio")
def _ratio(a):
    """SequenceMatcher(None, a, b).ratio(); "a_hex"/"b_hex" give a side as surrogatepass UTF-8 (DV-12)."""
    return difflib.SequenceMatcher(None, _tok_text(a, "a")[0], _tok_text(a, "b")[0]).ratio()


@fn("defense.apply_redaction")
def _apply_redaction(a):
    md = _hs("extensions.memory_defense")
    return md.apply_redaction(_arg(a, "content", str), frozenset(_arg(a, "exclude", list, [])))


# ---- chunking ----------------------------------------------------------------------------


def _chunk_args(a):
    return (
        _arg(a, "text", str),
        _arg(a, "max_chars", int),
        _arg(a, "structured_chunk_size", int, None),
        _arg(a, "max_attachments_per_chunk", int, None),
    )


@fn("retain.iter_chunks")
def _iter_chunks(a):
    text, max_chars, structured, attachments = _chunk_args(a)
    return list(_fx().iter_chunks(text, max_chars, structured, max_attachments_per_chunk=attachments))


@fn("retain.chunk_text")
def _chunk_text(a):
    text, max_chars, structured, attachments = _chunk_args(a)
    return _fx().chunk_text(text, max_chars, structured, max_attachments_per_chunk=attachments)


@fn("retain.split_chunk_for_output_retry")
def _split_chunk(a):
    return _fx()._split_chunk_for_output_retry(_arg(a, "chunk", str))


@fn("retain.compute_chunk_hash")
def _chunk_hash(a):
    return _hs("engine.retain.chunk_storage").compute_chunk_hash(_arg(a, "chunk_text", str))


@fn("retain.build_chunk_id")
def _chunk_id(a):
    return _hs("engine.chunk_ids").build_chunk_id(_arg(a, "bank_id", str), _arg(a, "document_id", str), _arg(a, "chunk_index", int))


@fn("retain.sha256_windowed")
def _sha256_windowed(a):
    return _me()._sha256_windowed(_arg(a, "text", str))


# ---- sub-batches -------------------------------------------------------------------------


def _contents(a):
    contents = _arg(a, "contents", list)
    if not all(isinstance(c, dict) for c in contents):
        raise OracleArgError("contents must be objects")
    return contents


@fn("retain.iter_raw_sub_batches")
def _iter_raw_sub_batches(a):
    return list(
        _me()._iter_raw_sub_batches(
            _contents(a),
            _arg(a, "tokens_per_batch", int),
            chunk_size=_arg(a, "chunk_size", int),
            structured_chunk_size=_arg(a, "structured_chunk_size", int, None),
            max_attachments_per_chunk=_arg(a, "max_attachments_per_chunk", int, 8),
            append_base_text=_arg(a, "append_base_text", dict, None),
        )
    )


@fn("retain.iter_sub_batches")
def _iter_sub_batches(a):
    """iter_sub_batches with a config carrying memory_defense (raw policy) and the attachment cap."""
    config = types.SimpleNamespace(
        memory_defense=_arg(a, "memory_defense", dict, None),
        retain_max_attachments_per_chunk=_arg(a, "max_attachments_per_chunk", int, 8),
    )
    return list(
        _me().iter_sub_batches(
            _contents(a),
            _arg(a, "tokens_per_batch", int),
            chunk_size=_arg(a, "chunk_size", int),
            structured_chunk_size=_arg(a, "structured_chunk_size", int, None),
            config=config,
            append_base_text=_arg(a, "append_base_text", dict, None),
        )
    )


@fn("retain.split_contents_into_async_children")
def _async_children(a):
    return _me()._split_contents_into_async_children(_contents(a), _arg(a, "tokens_per_batch", int))


@fn("retain.pack_native_chunks")
def _pack(a):
    return list(_me()._pack_native_chunks(_arg(a, "chunks", list), _arg(a, "tokens_per_batch", int)))


@fn("retain.span_of_native_chunks")
def _span(a):
    chunks = _arg(a, "chunks", list)
    if not chunks:
        raise OracleArgError("chunks must not be empty")
    return _me()._span_of_native_chunks(_arg(a, "source", str), chunks, _arg(a, "cursor", int, 0))


@fn("retain.rejoin_native_chunks")
def _rejoin(a):
    return _me()._rejoin_native_chunks(
        _arg(a, "chunks", list),
        _arg(a, "chunk_size", int),
        _arg(a, "structured_chunk_size", int, None),
        max_attachments_per_chunk=_arg(a, "max_attachments_per_chunk", int, 8),
    )


# ---- fold --------------------------------------------------------------------------------


def _member(m):
    if not isinstance(m, dict):
        raise OracleArgError("fold member must be an object")
    return _hs("engine.retain.fold").FoldMember(
        operation_id=_arg(m, "operation_id", str),
        contents=_arg(m, "contents", list),
        tenant_id=_arg(m, "tenant_id", str, None),
        api_key_id=_arg(m, "api_key_id", str, None),
        document_tags=_arg(m, "document_tags", list, None),
        strategy=_arg(m, "strategy", str, None),
        has_file_metadata=_arg(m, "has_file_metadata", bool, False),
    )


@fn("retain.plan_retain_fold")
def _plan_fold(a):
    """plan_retain_fold with count_tokens = the token_encoding counter the worker passes."""
    plan = _hs("engine.retain.fold").plan_retain_fold(
        _member(_arg(a, "primary", dict)),
        [_member(p) for p in _arg(a, "peers", list)],
        max_peers=_arg(a, "max_peers", int),
        token_budget=_arg(a, "token_budget", int),
        count_tokens=_hs("engine.token_encoding").count_tokens,
    )
    return {"members": [m.operation_id for m in plan.members], "deferred": plan.deferred, "peer_ids": plan.peer_ids}


@fn("retain.max_fold_peers_for_retry")
def _max_fold_peers(a):
    fold = _hs("engine.retain.fold")
    return fold.max_fold_peers_for_retry(_arg(a, "retry_count", int), _arg(a, "base", int, fold.DEFAULT_MAX_FOLD_PEERS))


@fn("retain.merge_fold_contents")
def _merge_fold(a):
    return _hs("engine.retain.fold").merge_fold_contents([_member(m) for m in _arg(a, "members", list)])


# ---- extraction --------------------------------------------------------------------------


@fn("retain.build_chunk_prompt_parts")
def _prompt_parts(a):
    """System prompt and user message for one chunk under the env's config (the free slots)."""
    parts = _fx().build_chunk_prompt_parts(
        _config_for(_arg(a, "env", dict, {})),
        chunk=_arg(a, "chunk", str),
        chunk_index=_arg(a, "chunk_index", int, 0),
        total_chunks=_arg(a, "total_chunks", int, 1),
        event_date=_opt_dt(_arg(a, "event_date", None, None)),
        context=_arg(a, "context", str, ""),
        metadata=_arg(a, "metadata", dict, None),
        agent_name=_arg(a, "agent_name", str, None),
    )
    return {"system_prompt": parts.system_prompt, "user_message": parts.user_message, "response_schema": parts.response_schema.__name__}


@fn("retain.coerce_fact_response")
def _coerce_fact_response(a):
    return _fx()._coerce_fact_response(_arg(a, "response", None, None))


@fn("retain.coerce_entity_strings")
def _coerce_entity_strings(a):
    return _fx()._coerce_entity_strings(_arg(a, "value", None, None))


@fn("retain.infer_temporal_date")
def _infer_temporal_date(a):
    return _fx()._infer_temporal_date(_arg(a, "fact_text", str), _opt_dt(_arg(a, "event_date", None, None)))


class _ScriptedLLM:
    """The retain LLM: answers each call with the next scripted reply and records the request."""

    model = "fake-model"
    provider = "fake"

    def __init__(self, replies):
        self._replies = list(replies)
        self.calls = []

    async def call(self, **kw):
        self.calls.append(
            {
                "messages": kw["messages"],
                "scope": kw.get("scope"),
                "temperature": kw.get("temperature"),
                "strict_schema": kw.get("strict_schema"),
                "max_completion_tokens": kw.get("max_completion_tokens"),
                "skip_validation": kw.get("skip_validation"),
            }
        )
        if not self._replies:
            raise OracleArgError("replies exhausted")
        r = self._replies.pop(0)
        if not isinstance(r, dict) or "content" not in r:
            raise OracleArgError("reply must be {content, input_tokens?, output_tokens?}")
        rm = _hs("engine.response_models")
        usage = rm.TokenUsage(
            input_tokens=r.get("input_tokens", 0),
            output_tokens=r.get("output_tokens", 0),
            total_tokens=r.get("input_tokens", 0) + r.get("output_tokens", 0),
        )
        return rm.LLMCallResult(content=r["content"], usage=usage)


@fn("retain.extract_facts_from_chunk")
def _extract_chunk(a):
    """_extract_facts_from_chunk against scripted replies: the lenient fact parse, the retry loop and
    the re-asks. Returns the facts, the summed usage, every request, and the error it ended with."""
    llm = _ScriptedLLM(_arg(a, "replies", list))
    out = {"facts": None, "usage": None, "calls": llm.calls, "error": None}
    try:
        facts, usage = asyncio.run(
            _fx()._extract_facts_from_chunk(
                _arg(a, "chunk", str),
                _arg(a, "chunk_index", int, 0),
                _arg(a, "total_chunks", int, 1),
                _opt_dt(_arg(a, "event_date", None, None)),
                _arg(a, "context", str, ""),
                llm,
                _config_for(_arg(a, "env", dict, {})),
                agent_name=_arg(a, "agent_name", str, None),
                metadata=_arg(a, "metadata", dict, None),
            )
        )
    except OracleArgError:
        raise
    except Exception as e:  # noqa: BLE001 - the error is part of the answer
        out["error"] = {"class": type(e).__name__, "message": str(e)}
        return out
    out["facts"] = facts
    out["usage"] = usage
    return out


def _relation(r):
    if not isinstance(r, dict):
        raise OracleArgError("relation must be an object")
    return types.SimpleNamespace(relation_type=r.get("relation_type"), target_fact_index=r.get("target_fact_index"))


@fn("retain.convert_causal_relations")
def _convert_causal(a):
    rels = [_relation(r) for r in _arg(a, "relations", list)]
    return _fx()._convert_causal_relations(rels, _arg(a, "start", int), _arg(a, "size", int))


def _causal(r):
    return _hs("engine.retain.types").CausalRelation(relation_type=r["relation_type"], target_fact_index=r["target_fact_index"])


@fn("retain.remap_causal_relations")
def _remap_causal(a):
    per_fact = [[_causal(r) for r in rels] for rels in _arg(a, "relations_per_fact", list)]
    return _orc()._remap_causal_relations(per_fact, _arg(a, "retained_index_by_original", list))


class _ForgettingResolver:
    def __init__(self):
        self.forgotten = []

    def forget_pending_mentions(self, entity_ids):
        self.forgotten.append(list(entity_ids))


@fn("retain.drop_committed_chunks")
def _drop_committed(a):
    """_drop_committed_chunks over facts named "f<i>" by position; returns what survives, in order."""
    rt = _hs("engine.retain.types")
    chunk_meta = [rt.ChunkMetadata(**c) for c in _arg(a, "chunk_meta", list)]
    facts = _arg(a, "facts", list)
    extracted = [
        rt.ExtractedFact(fact_text=f"f{i}", fact_type="world", chunk_index=f["chunk_index"], causal_relations=[_causal(r) for r in f.get("causal", [])])
        for i, f in enumerate(facts)
    ]
    processed = [types.SimpleNamespace(fact_text=f"f{i}", causal_relations=list(e.causal_relations)) for i, e in enumerate(extracted)]
    phase1 = rt.Phase1Result(
        entities=rt.EntityResolutionResult(
            resolved_entities=[rt.ResolvedEntity(**e) for e in _arg(a, "resolved_entities", list)],
            entity_to_unit=[tuple(x) for x in _arg(a, "entity_to_unit", list)],
            unit_to_entity_ids=_arg(a, "unit_to_entity_ids", dict),
        ),
        semantic_ann_links=[tuple(x) for x in _arg(a, "semantic_ann_links", list)],
    )
    resolver = _ForgettingResolver()
    result = _orc()._drop_committed_chunks(set(_arg(a, "dropped", list)), chunk_meta, extracted, processed, phase1, resolver)
    return {
        "chunk_meta": chunk_meta,
        "extracted": [{"fact_text": f.fact_text, "causal_relations": f.causal_relations} for f in extracted],
        "processed": [{"fact_text": f.fact_text, "causal_relations": f.causal_relations} for f in processed],
        "phase1": result,
        "forgotten": resolver.forgotten,
    }


# ---- dates -------------------------------------------------------------------------------


@fn("retain.parse_datetime")
def _parse_datetime(a):
    """fact_extraction._parse_datetime: dateutil isoparse, placeholder years to None, naive read in default_tz."""
    return _fx()._parse_datetime(_arg(a, "date_str", str), _zone(a))


@fn("retain.parse_datetime_flexible")
def _parse_flexible(a):
    """parse_datetime_flexible of a string "value", or of a datetime given as "dt"."""
    value = _datetime(a["dt"]) if "dt" in a else _arg(a, "value", None)
    return _orc().parse_datetime_flexible(value, _zone(a))


def _fact_dates(f):
    """A fact's temporal fields: {"$datetime": ...} becomes a datetime, a string stays a string."""
    return {k: (_datetime(v["$datetime"]) if isinstance(v, dict) and "$datetime" in v else v) for k, v in f.items()}


@fn("retain.add_temporal_offsets")
def _temporal_offsets(a):
    rt = _hs("engine.retain.types")
    facts = []
    for f in _arg(a, "facts", list):
        d = _fact_dates(f)
        facts.append(
            rt.ExtractedFact(
                fact_text="f",
                fact_type="world",
                occurred_start=d.get("occurred_start"),
                occurred_end=d.get("occurred_end"),
                mentioned_at=d.get("mentioned_at"),
            )
        )
    _fx()._add_temporal_offsets(facts, [])
    return [{"occurred_start": f.occurred_start, "occurred_end": f.occurred_end, "mentioned_at": f.mentioned_at} for f in facts]


@fn("retain.augment_texts_with_dates")
def _augment(a):
    ep = _hs("engine.retain.embedding_processing")
    rt = _hs("engine.retain.types")
    facts = []
    for f in _arg(a, "facts", list):
        facts.append(
            rt.ExtractedFact(
                fact_text=_arg(f, "fact_text", str),
                fact_type="world",
                entities=_arg(f, "entities", list, []),
                occurred_start=_opt_dt(f.get("occurred_start")),
                occurred_end=_opt_dt(f.get("occurred_end")),
                mentioned_at=_opt_dt(f.get("mentioned_at")),
            )
        )
    return ep.augment_texts_with_dates(facts, ep.format_readable_date)


# ---- writes ------------------------------------------------------------------------------

_INSERT_FACT_COLUMNS = (
    "fact_texts",
    "embeddings",
    "event_dates",
    "occurred_starts",
    "occurred_ends",
    "mentioned_ats",
    "contexts",
    "fact_types",
    "metadata_jsons",
    "chunk_ids",
    "document_ids",
    "tags_list",
    "observation_scopes_list",
    "text_signals_list",
    "attachment_ids_list",
)


class _CapturingOps:
    def __init__(self):
        self.captured = None

    async def insert_facts_batch(self, conn, bank_id, *columns, text_search_extension=None):
        self.captured = dict(zip(_INSERT_FACT_COLUMNS, columns, strict=True))
        self.captured["text_search_extension"] = text_search_extension
        return []


@fn("retain.insert_facts_params")
def _insert_facts_params(a):
    """The parameter arrays insert_facts binds for the memory_units INSERT (text_signals, the pgvector
    literal, metadata/tags/observation_scopes JSON, sanitized text and context)."""
    facts = []
    for f in _arg(a, "facts", list):
        facts.append(
            types.SimpleNamespace(
                fact_text=_arg(f, "fact_text", str),
                embedding=array("f", [_float(x) for x in _arg(f, "embedding", list, [0.5])]),
                occurred_start=_opt_dt(f.get("occurred_start")),
                occurred_end=_opt_dt(f.get("occurred_end")),
                mentioned_at=_opt_dt(f.get("mentioned_at")),
                context=_arg(f, "context", str, ""),
                fact_type=_arg(f, "fact_type", str, "world"),
                metadata=_arg(f, "metadata", dict, {}),
                chunk_id=_arg(f, "chunk_id", str, None),
                document_id=_arg(f, "document_id", str, None),
                tags=_arg(f, "tags", list, []),
                observation_scopes=f.get("observation_scopes"),
                entities=[types.SimpleNamespace(name=n) for n in _arg(f, "entities", list, [])],
                attachment_ids=_arg(f, "attachment_ids", list, []),
            )
        )
    ops = _CapturingOps()
    with _global_config(_arg(a, "env", dict, {})):
        asyncio.run(
            _hs("engine.memories.pg.writes").insert_facts(
                conn=None, ops=ops, bank_id="b", facts=facts, document_id=_arg(a, "document_id", str, None)
            )
        )
    return ops.captured


@fn("retain.embedding_to_pgvector")
def _pgvector(a):
    """embedding_to_pgvector of a packed float32 array ("array_f", what retain carries) or a float list."""
    values = [_float(x) for x in _arg(a, "values", list)]
    form = _arg(a, "form", str, "array_f")
    if form == "array_f":
        emb = array("f", values)
    elif form == "list":
        emb = values
    else:
        raise OracleArgError(f"bad form {form!r}")
    return _hs("engine.retain.types").embedding_to_pgvector(emb)


@fn("retain.estimate_chunk_bytes")
def _estimate_chunk_bytes(a):
    rt = _hs("engine.retain.types")
    processed = [
        types.SimpleNamespace(fact_text=p.get("fact_text"), context=p.get("context"), embedding=array("f", [0.0] * _arg(p, "embedding_dim", int)))
        for p in _arg(a, "processed", list)
    ]
    extracted = [types.SimpleNamespace(fact_text=e.get("fact_text"), context=e.get("context")) for e in _arg(a, "extracted", list)]
    chunk_meta = [rt.ChunkMetadata(chunk_text=c.get("chunk_text"), fact_count=0, content_index=0, chunk_index=i) for i, c in enumerate(_arg(a, "chunk_meta", list))]
    return _hs("engine.retain.memory_budget").estimate_chunk_bytes(processed, extracted, chunk_meta)


# ---- retain params and contents ----------------------------------------------------------


def _items_with_dates(items):
    """Items whose event_date {"$datetime": ...} becomes a datetime (callers hand both forms)."""
    out = []
    for it in items:
        if not isinstance(it, dict):
            raise OracleArgError("content must be an object")
        it = dict(it)
        ev = it.get("event_date")
        if isinstance(ev, dict) and "$datetime" in ev:
            it["event_date"] = _datetime(ev["$datetime"])
        out.append(it)
    return out


@fn("retain.build_retain_params")
def _build_retain_params(a):
    doc = _arg(a, "doc_contents", list, None)
    if doc is not None:
        doc = list(zip((d[0] for d in doc), _items_with_dates([d[1] for d in doc]), strict=True))
    params, tags = _orc()._build_retain_params(_items_with_dates(_arg(a, "contents", list)), _arg(a, "document_tags", list, None), doc)
    return {"retain_params": params, "merged_tags": tags}


@fn("retain.build_contents")
def _build_contents(a):
    """_build_contents with datetime.now pinned to "now" (an aware datetime) for undated items."""
    orc = _orc()
    now = _datetime(_arg(a, "now", None, "2026-01-01T00:00:00+00:00"))

    class _AnyDatetime(type):
        def __instancecheck__(cls, obj):
            return isinstance(obj, _dt.datetime)

    class _Frozen(_dt.datetime, metaclass=_AnyDatetime):
        @classmethod
        def now(cls, tz=None):
            return now.astimezone(tz) if tz is not None else now.replace(tzinfo=None)

    saved = orc.datetime
    orc.datetime = _Frozen
    try:
        return orc._build_contents(_items_with_dates(_arg(a, "contents", list)), _arg(a, "document_tags", list, None), _zone(a))
    finally:
        orc.datetime = saved


@fn("retain.join_document_parts")
def _join_parts(a):
    return _orc().join_document_parts(_arg(a, "texts", list))


@fn("retain.merge_json_array_parts")
def _merge_json_parts(a):
    return _orc().merge_json_array_parts(_arg(a, "texts", list))


@fn("retain.same_fields_but_content")
def _same_fields_but_content(a):
    return _orc()._same_fields_but_content(_items_with_dates(_arg(a, "contents", list)))


@fn("retain.is_strict_append_of_stored_document")
def _is_strict_append(a):
    return _orc()._is_strict_append_of_stored_document(
        _arg(a, "stored_original_text", str, None), _arg(a, "full_document_body", str, None)
    )


@fn("retain.delta_batches")
def _delta_batches(a):
    return _orc()._delta_batches(_arg(a, "indices", list), _arg(a, "batch_size", int))


def _int_keyed(pairs):
    return {int(k): v for k, v in pairs}


@fn("retain.chunks_moved_since_plan")
def _chunks_moved(a):
    return _orc()._chunks_moved_since_plan(
        _int_keyed(_arg(a, "stored", list)), _int_keyed(_arg(a, "planned", list)), _int_keyed(_arg(a, "written", list))
    )


@fn("retain.classify_chunk_diff")
def _classify_chunk_diff(a):
    from types import SimpleNamespace

    # The stored chunks are read ORDER BY chunk_index.
    existing = {c[0]: SimpleNamespace(content_hash=c[1]) for c in sorted(_arg(a, "stored", list), key=lambda c: c[0])}
    d = _orc()._classify_chunk_diff(existing, dict(enumerate(_arg(a, "new_hashes", list))))
    return [d.unchanged, d.changed, d.new, d.removed]


@fn("retain.build_delta_contents")
def _build_delta_contents(a):
    from hindsight_api.engine.retain.types import RetainContent

    contents = [RetainContent(content=c[0], context=c[1]) for c in _arg(a, "contents", list)]
    chunks = dict(enumerate(_arg(a, "chunks", list)))
    out, m = _orc()._build_delta_contents(contents, chunks, _arg(a, "to_process", list))
    return [
        [[c.content, c.context, c.context_before, c.context_after, c.document_chunk_index, c.document_chunk_count] for c in out],
        sorted(m.items()),
    ]


@fn("retain.chunk_ends_body")
def _chunk_ends_body(a):
    return _orc()._chunk_ends_body(_arg(a, "body", str), _arg(a, "chunk", str), _arg(a, "previous", str, None))


@fn("retain.assert_append_extends_stored_body")
def _assert_append(a):
    _orc().assert_append_extends_stored_body(
        _arg(a, "stored_original_text", str, None), _arg(a, "new_body", str), document_id=_arg(a, "document_id", str, "d")
    )
    return None


# ---- scan chunking (1.3.3, 8c67c156b) ------------------------------------------------------


def _scan():
    return _hs("engine.retain.scan")


def _scan_turns(a):
    return [_scan().Turn(r, t, at) for r, t, at in _arg(a, "turns", list)]


@fn("retain.scan_turn_lines")
def _scan_turn_lines(a):
    return _scan().turn_lines(_arg(a, "content", str))


@fn("retain.scan_parse_turns")
def _scan_parse_turns(a):
    return [[t.role, t.text, t.at] for t in _scan().parse_turns(_arg(a, "lines", list))]


@fn("retain.scan_outline")
def _scan_outline(a):
    return _scan().outline(_scan_turns(a), _arg(a, "first_id", int, 0))


@fn("retain.scan_pieces_from_starts")
def _scan_pieces(a):
    return _scan().pieces_from_starts(_scan_turns(a), _arg(a, "starts", list))


@fn("retain.scan_split_validate")
def _scan_split_validate(a):
    from pydantic import ValidationError

    try:
        return {"starts": _scan().Split.model_validate(a.get("value")).starts}
    except ValidationError as e:
        return {"errors": [[x["type"], list(x["loc"])] for x in e.errors()]}


@fn("retain.scan_related_validate")
def _scan_related_validate(a):
    from pydantic import ValidationError

    try:
        return {"turns": _scan().Related.model_validate(a.get("value")).turns}
    except ValidationError as e:
        return {"errors": [[x["type"], list(x["loc"])] for x in e.errors()]}


@fn("retain.scan_related_context")
def _scan_related_context(a):
    """related_context with a relate call that picks "turns"."""
    scan = _scan()
    prompts = []

    async def ask(prompt, model, scope):
        prompts.append([scope, model.__name__, prompt])
        return scan.Related(turns=_arg(a, "turns", list))

    context = asyncio.run(scan.related_context(_arg(a, "earlier", str), _arg(a, "content", str), ask))
    return {"context": context, "prompts": prompts}


@fn("retain.scan_split_pieces")
def _scan_split_pieces(a):
    """split_pieces with a split call answering each window's prompt from "starts" (by window)."""
    scan = _scan()
    answers = _arg(a, "starts", list)
    prompts = []

    async def ask(prompt, model, scope):
        prompts.append(prompt)
        return scan.Split(starts=answers[len(prompts) - 1] if len(prompts) <= len(answers) else [])

    pieces = asyncio.run(scan.split_pieces(_scan_turns(a), ask))
    return {"pieces": pieces, "prompts": prompts}


@fn("retain.scan_reads_whole_document")
def _scan_reads_whole(a):
    cfg = types.SimpleNamespace(
        retain_chunking=_arg(a, "chunking", str),
        retain_extraction_mode=_arg(a, "mode", str),
        retain_batch_enabled=_arg(a, "batch", bool),
    )
    return _scan().reads_whole_document(cfg, _arg(a, "content", str))


# ---- entities ----------------------------------------------------------------------------


@fn("retain.normalize_entity_name")
def _normalize_entity_name(a):
    return _hs("engine.retain.entity_processing")._normalize_entity_name(_arg(a, "name", str))


@fn("retain.store_entity_names")
def _store_entity_names(a):
    return _hs("engine.retain.entity_processing").store_entity_names(_arg(a, "entities", list))


@fn("retain.prepare_entities_for_resolution")
def _prepare_entities(a):
    flat, per_unit, to_unit = _links()._prepare_entities_for_resolution(
        _arg(a, "unit_ids", list),
        _arg(a, "sentences", list),
        [_opt_dt(d) for d in _arg(a, "fact_dates", list)],
        _arg(a, "llm_entities", list),
    )
    return {"flat": flat, "per_unit": per_unit, "entity_to_unit": to_unit}


@fn("retain.trigram_set_similarity")
def _trigram_set_similarity(a):
    return _hs("engine.trigram").trigram_set_similarity(set(_arg(a, "a", list)), set(_arg(a, "b", list)))


@fn("retain.tokens_match")
def _tokens_match(a):
    return _er()._tokens_match(_arg(a, "a", str), _arg(a, "b", str))


@fn("retain.numbers_in")
def _numbers_in(a):
    return sorted(_er()._numbers_in(_arg(a, "name", str)))


@fn("retain.tokens_are_compatible")
def _tokens_are_compatible(a):
    return _er()._tokens_are_compatible(_arg(a, "a", str), _arg(a, "b", str))


@fn("retain.find_intrabatch_similar_pairs")
def _intrabatch_pairs(a):
    pairs = _er()._find_intrabatch_similar_pairs(_arg(a, "names", list), _float(_arg(a, "threshold")))
    return [[p.name_a, p.name_b] for p in pairs]


@fn("retain.cluster_new_entity_names")
def _cluster(a):
    er = _er()
    pairs = [er._SimilarNamePair(name_a=x, name_b=y) for x, y in _arg(a, "pairs", list)]
    return er._cluster_new_entity_names(_arg(a, "rep_by_lower", dict), _arg(a, "count_by_lower", dict), pairs)


class _EntityOps:
    """bulk_insert_entities answers every name as new (id "new:<name>"), except names listed as
    existing, which conflict and come back from the fallback SELECT as "old:<name>"."""

    def __init__(self, existing):
        self.existing = {n.lower(): n for n in existing}
        self.inserted = []
        self.missing = []

    async def bulk_insert_entities(self, conn, table, bank_id, names, dates, kinds):
        self.inserted.append({"names": list(names), "dates": list(dates), "kinds": list(kinds)})
        return {n.lower(): f"new:{n}" for n in names if n.lower() not in self.existing}

    async def fetch_missing_entity_ids(self, conn, table, bank_id, names):
        self.missing.append(list(names))
        return [
            {"name_lower": n.lower(), "id": f"old:{self.existing[n.lower()]}", "canonical_name": self.existing[n.lower()], "input_name": n}
            for n in names
            if n.lower() in self.existing
        ]


def _candidate(c):
    if not isinstance(c, list) or len(c) != 5:
        raise OracleArgError("candidate must be [id, canonical_name, metadata, last_seen, mention_count]")
    return (c[0], c[1], c[2], _opt_dt(c[3]), c[4])


@fn("retain.resolve_from_candidates")
def _resolve_from_candidates(a):
    """Mention scoring: EntityResolver._resolve_from_candidates over prefetched candidates and
    co-occurrences, then the in-batch clustering of the names to create. The co-occurrence vote sums
    over a set of names, so it runs where PYTHONHASHSEED=0 applies, as in the reference server."""
    if sys.flags.hash_randomization:
        return _seeded("retain.resolve_from_candidates", a)
    er = _er()
    ops = _EntityOps(_arg(a, "existing", list, []))
    resolver = er.EntityResolver(
        types.SimpleNamespace(ops=ops),
        entity_lookup="trigram",
        intrabatch_merge_similarity=_float(_arg(a, "intrabatch_merge_similarity", None, 0.5)),
        entity_resolution_max_candidates=_arg(a, "entity_resolution_max_candidates", int, 200),
        merge_min_similarity=_float(_arg(a, "merge_min_similarity", None, 0.3)),
    )
    entities = []
    for e in _arg(a, "entities_data", list):
        e = dict(e)
        if "event_date" in e:
            e["event_date"] = _opt_dt(e["event_date"])
        e.setdefault("nearby_entities", [])
        entities.append(e)
    labels = _arg(a, "entity_labels", None, None)
    candidates = {k: [_candidate(c) for c in v] for k, v in _arg(a, "all_candidates", dict).items()}
    cooc = {k: set(v) for k, v in _arg(a, "cooccurrence_map", dict, {}).items()}

    async def run():
        resolved = await resolver._resolve_from_candidates(
            object(),
            "b",
            entities,
            _opt_dt(_arg(a, "unit_event_date", None, None)),
            candidates,
            cooc,
            er.EntityResolver._build_labels_lookup(labels),
            er._parse_entity_labels(labels),
            _arg(a, "cooccurrence_degrees", dict, None),
        )
        return resolved, resolver._pending_stats.get(resolver._task_key(), [])

    resolved, pending = asyncio.run(run())
    return {"resolved": resolved, "pending": pending, "inserted": ops.inserted, "missing": ops.missing}


# ---- links -------------------------------------------------------------------------------


def _link(lnk):
    if not isinstance(lnk, list) or len(lnk) != 5:
        raise OracleArgError("link must be [from, to, type, weight, entity_id]")
    return (lnk[0], lnk[1], lnk[2], _float(lnk[3]), lnk[4])


@fn("retain.within_batch_temporal_links")
def _within_batch_temporal(a):
    units = {}
    for unit_id, ev, fact_type in _arg(a, "units", list):
        units[unit_id] = (_opt_dt(ev), fact_type)
    return _links()._within_batch_temporal_links(
        units, _arg(a, "time_window_hours", int), _arg(a, "max_per_unit", int, _links().MAX_TEMPORAL_LINKS_PER_UNIT)
    )


@fn("retain.cap_links_per_unit")
def _cap_links(a):
    links = _links()
    return links._cap_links_per_unit([_link(x) for x in _arg(a, "links", list)], _arg(a, "max_per_unit", int, links.MAX_TEMPORAL_LINKS_PER_UNIT))


@fn("retain.lock_order_key")
def _lock_order_key(a):
    """The insert order of _bulk_insert_links: links sorted by _lock_order_key, with their keys."""
    links = _links()
    rows = sorted((_link(x) for x in _arg(a, "links", list)), key=links._lock_order_key)
    return [{"link": r, "key": links._lock_order_key(r)} for r in rows]


@fn("retain.causal_links")
def _causal_links(a):
    """_causal_links: the count and the rows in the order _bulk_insert_links writes them."""
    links = _links()
    taxonomy = _arg(a, "taxonomy", str, "canonical")
    if taxonomy not in ("canonical", "legacy"):
        raise OracleArgError("taxonomy must be canonical or legacy")
    allowed = links.CANONICAL_CAUSAL_LINK_TYPES if taxonomy == "canonical" else links.LEGACY_CAUSAL_LINK_TYPES
    per_fact = [[_causal(r) for r in rels] for rels in _arg(a, "relations_per_fact", list)]
    rows = links._causal_links(_arg(a, "unit_ids", list), per_fact, allowed)
    return {"count": len(rows), "links": sorted(rows, key=links._lock_order_key)}


@fn("retain.compute_semantic_links_within_batch")
def _semantic_within_batch(a):
    """float32 BLAS in the reference; Go compares weights and the 0.7 band under P2-DV-9."""
    embeddings = [array("f", [_float(x) for x in e]) for e in _arg(a, "embeddings", list)]
    return _links().compute_semantic_links_within_batch(
        _arg(a, "unit_ids", list), embeddings, _arg(a, "top_k", int, 50), threshold=_float(_arg(a, "threshold"))
    )


# ---- seeds -------------------------------------------------------------------------------

_TEXTS = [
    "",
    "Short note.",
    "Alice met Bob in Paris yesterday. They talked about the new project! Was it fun? Yes.",
    "Привет! Вчера Иван ездил в Москву. Завтра он вернётся в Санкт-Петербург.",
    "Grüße aus München. Übermorgen fährt Jürgen nach Köln. Das Wetter ist schön.",
    "東京で会議がありました。来週は大阪です。",
    "👨‍👩‍👧 family trip 🧠 naïve café nbsp line para",
    "İstanbul ıI ß ΣΊΣΥΦΟΣ σς \x1c\x1d\x1e\x1f \x85 tab\tcr\r\nlf",
]
_SENTENCES = [
    "The quarterly review covered revenue, hiring and the roadmap for next year. ",
    "Maria said the deployment slipped by two weeks because of the database migration. ",
    "Вчера команда обсуждала перенос сервиса в новый дата-центр. ",
    "Am Montag hat Jürgen die Präsentation für den Kunden in Köln vorbereitet. ",
    "Then we went hiking!\n\nThe trail was long? It was 12 km.\n",
]


def _long(n_chars, offset=0):
    out, i = [], offset
    while sum(len(s) for s in out) < n_chars:
        out.append(_SENTENCES[i % len(_SENTENCES)])
        i += 1
    return "".join(out)


def _conversation(turns, size=60):
    return json.dumps(
        [{"role": "user" if i % 2 == 0 else "assistant", "content": _long(size, i)} for i in range(turns)], ensure_ascii=False
    )


def _jsonl(lines, size=50):
    return "\n".join(json.dumps({"ts": i, "msg": _long(size, i)}, ensure_ascii=False) for i in range(lines))


def _fact(what, **kw):
    f = {"what": what, "fact_type": "world", "fact_kind": "conversation"}
    f.update(kw)
    return f


def seeds():
    out = []

    def add(name, args, expect="ok"):
        out.append((name, args, expect))

    long_text = _long(7000)
    conv = _conversation(12)
    jsonl = _jsonl(15)

    # llm / difflib / defense
    for jt in ('{"a": "x\\ud800y", "k\\u0000": ["\\udc00", 1.5, {"n": null}]}', '"\\ud83d\\ude00 ok"', "[1, 2.0, true]"):
        add("llm.sanitize_value", {"json_text": jt})
    add("llm.sanitize_value", {"value": {"t": "a\u0000b\x07c", "l": ["￾", "ok"]}})
    for raw in (
        '{"facts": []}',
        '```json\n{"facts": [{"what": "x"}]}\n```',
        '{"facts": [{"what": "line\nbreak"}]}',
        '{"facts": [{"what": "a",}],}',
        "{'facts': [{'what': 'single'}]}",
        '{"facts": [{"what": "unterminated',
        '{"x": "\\ud83d"}',
    ):
        add("llm.parse_llm_json", {"raw": raw})
    add("llm.parse_llm_json", {"raw": ""}, "JSONDecodeError")
    for x, y in (("John Smith", "Jane Smith"), ("", ""), ("abc", ""), ("Dr Waler", "Dr Wall"), ("x" * 250 + "y", "y" + "x" * 240)):
        add("difflib.ratio", {"a": x, "b": y})
    secrets = (
        "key sk-proj-abcdefghijklmnopqrstuvwxyz0123456789 and ghp_abcdefghijklmnopqrstuvwxyz0123456789"
        " card 4111 1111 1111 1111 mail a.b@example.com uuid 123e4567-e89b-12d3-a456-426614174000"
    )
    add("defense.apply_redaction", {"content": secrets})
    add("defense.apply_redaction", {"content": secrets, "exclude": ["email"]})
    add("defense.apply_redaction", {"content": "card 4111111111111112 and 0000000000000000"})
    add("defense.apply_redaction", {"content": _TEXTS[3]})

    # chunking
    for text in _TEXTS + [long_text, conv, jsonl, '{"one": "object"}', "[1, 2]"]:
        add("retain.chunk_text", {"text": text, "max_chars": 300})
    add("retain.chunk_text", {"text": conv, "max_chars": 200, "structured_chunk_size": 500})
    add("retain.chunk_text", {"text": jsonl, "max_chars": 120, "structured_chunk_size": 400, "max_attachments_per_chunk": 8})
    add("retain.chunk_text", {"text": long_text, "max_chars": 3000})
    add("retain.chunk_text", {"text": "a" * 900, "max_chars": 100})
    add("retain.iter_chunks", {"text": long_text, "max_chars": 500})
    add("retain.iter_chunks", {"text": conv, "max_chars": 300})
    add("retain.chunk_text", {"text": "x", "max_chars": "3"}, "OracleArgError")
    for chunk in (_long(1200), _long(400), _conversation(6, 150), _conversation(1, 900), "[" + json.dumps({"c": 1}) + "]" + " " * 600, _long(1500, 4)):
        add("retain.split_chunk_for_output_retry", {"chunk": chunk})
    for t in ("", "abc", _TEXTS[6], long_text):
        add("retain.compute_chunk_hash", {"chunk_text": t})
        add("retain.sha256_windowed", {"text": t})
    for bank, doc, idx in (("bank", "doc", 0), ("my_bank", "doc~1_x", 12), ("b", "", 3), ("ü", "日本", 7)):
        add("retain.build_chunk_id", {"bank_id": bank, "document_id": doc, "chunk_index": idx})

    # sub-batches
    items = [
        {"content": _long(800), "document_id": "d1", "context": "c"},
        {"content": _long(900, 1), "document_id": "d2", "tags": ["t"]},
        {"content": long_text, "document_id": "d3", "update_mode": "append"},
        {"content": "", "document_id": "d4"},
        {"content": conv, "document_id": "d5"},
    ]
    add("retain.iter_raw_sub_batches", {"contents": items, "tokens_per_batch": 400, "chunk_size": 600})
    add("retain.iter_raw_sub_batches", {"contents": items, "tokens_per_batch": 400, "chunk_size": 600, "append_base_text": {"d3": "Stored body."}})
    add("retain.iter_raw_sub_batches", {"contents": [{"content": jsonl, "document_id": "j"}], "tokens_per_batch": 100, "chunk_size": 200})
    add("retain.iter_raw_sub_batches", {"contents": [{"content": conv, "document_id": "c"}], "tokens_per_batch": 120, "chunk_size": 200, "structured_chunk_size": 300})
    add("retain.iter_raw_sub_batches", {"contents": items[:2], "tokens_per_batch": 10000, "chunk_size": 3000})
    defense = {"rules": [{"on": "sensitive_data", "action": "redact"}]}
    add("retain.iter_sub_batches", {"contents": items, "tokens_per_batch": 400, "chunk_size": 600})
    add("retain.iter_sub_batches", {"contents": [{"content": secrets + " " + long_text, "document_id": "s"}], "tokens_per_batch": 300, "chunk_size": 500, "memory_defense": defense})
    add("retain.iter_sub_batches", {"contents": [], "tokens_per_batch": 300, "chunk_size": 500})
    add("retain.split_contents_into_async_children", {"contents": items, "tokens_per_batch": 400})
    add("retain.split_contents_into_async_children", {"contents": items, "tokens_per_batch": 100000})
    add("retain.split_contents_into_async_children", {"contents": [{"content": None}, {}], "tokens_per_batch": 1})
    chunks = [_long(300, i) for i in range(6)]
    add("retain.pack_native_chunks", {"chunks": chunks, "tokens_per_batch": 150})
    add("retain.pack_native_chunks", {"chunks": [], "tokens_per_batch": 10})
    add("retain.span_of_native_chunks", {"source": "aa bb cc dd", "chunks": ["bb", "cc"], "cursor": 0})
    add("retain.span_of_native_chunks", {"source": "aa bb cc dd", "chunks": ["bb", "zz"], "cursor": 0})
    add("retain.span_of_native_chunks", {"source": "aa bb cc bb", "chunks": ["bb"], "cursor": 4})
    add("retain.span_of_native_chunks", {"source": "x", "chunks": []}, "OracleArgError")
    native = _fx_chunks(long_text, 500)
    add("retain.rejoin_native_chunks", {"chunks": native[:3], "chunk_size": 500})
    add("retain.rejoin_native_chunks", {"chunks": _fx_chunks(conv, 300)[:2], "chunk_size": 300})
    add("retain.rejoin_native_chunks", {"chunks": ["only"], "chunk_size": 10})
    add("retain.rejoin_native_chunks", {"chunks": ["a" * 20, "b" * 20], "chunk_size": 10})

    # fold
    def mem(op, mode="append", **kw):
        m = {"operation_id": op, "contents": [{"content": _long(200, len(op)), "update_mode": mode}]}
        m.update(kw)
        return m

    peers = [mem("p1"), mem("p2"), mem("p3", document_tags=["x"]), mem("p4")]
    add("retain.plan_retain_fold", {"primary": mem("p0"), "peers": peers, "max_peers": 16, "token_budget": 10000})
    add("retain.plan_retain_fold", {"primary": mem("p0"), "peers": peers, "max_peers": 1, "token_budget": 10000})
    add("retain.plan_retain_fold", {"primary": mem("p0"), "peers": peers, "max_peers": 16, "token_budget": 100})
    add("retain.plan_retain_fold", {"primary": mem("p0", mode="replace"), "peers": peers, "max_peers": 16, "token_budget": 10000})
    add("retain.plan_retain_fold", {"primary": mem("p0", tenant_id="t"), "peers": [mem("p1", tenant_id="t"), mem("p2", strategy="s")], "max_peers": 0, "token_budget": 10000})
    add("retain.plan_retain_fold", {"primary": mem("p0", document_tags=["b", "a"]), "peers": [mem("p1", document_tags=["a", "b"]), mem("p2", has_file_metadata=True)], "max_peers": 4, "token_budget": 10000})
    for rc in (-1, 0, 1, 3, 5, 70):
        add("retain.max_fold_peers_for_retry", {"retry_count": rc})
    add("retain.max_fold_peers_for_retry", {"retry_count": 2, "base": 3})
    add("retain.merge_fold_contents", {"members": [mem("a"), mem("b"), {"operation_id": "c", "contents": []}]})

    # extraction
    ev = "2024-06-05T14:30:00+01:00"
    add("retain.build_chunk_prompt_parts", {"chunk": _TEXTS[2], "context": "chat", "event_date": ev})
    add("retain.build_chunk_prompt_parts", {"chunk": _TEXTS[3], "chunk_index": 2, "total_chunks": 5, "metadata": {"source": "slack", "n": "1"}, "agent_name": "Hermes"})
    add("retain.build_chunk_prompt_parts", {"chunk": _TEXTS[4], "agent_name": "Hermes", "context": "ctx {x} {{y}}", "env": {"HINDSIGHT_API_RETAIN_MISSION": "Track people {x} {{y}}"}})
    add("retain.build_chunk_prompt_parts", {"chunk": _TEXTS[6], "event_date": "2024-01-01T00:00:00", "env": {"HINDSIGHT_API_LLM_OUTPUT_LANGUAGE": "German"}})
    for resp in ({"facts": []}, {"facts": None}, [{"what": "a"}], [{"what": "a"}, 1], "text", None, {"x": 1}):
        add("retain.coerce_fact_response", {"response": resp})
    for v in (None, "x", ["a", {"text": "b"}, {"text": 3}, 2026, 1.5, True, None, ["n"]], []):
        add("retain.coerce_entity_strings", {"value": v})
    for text in ("We met last night", "TOMORROW we fly", "tonite party", "Next Month launch", "nothing here", "yesterday's news"):
        add("retain.infer_temporal_date", {"fact_text": text, "event_date": ev})
    add("retain.infer_temporal_date", {"fact_text": "today", "event_date": None})
    add("retain.infer_temporal_date", {"fact_text": "last week", "event_date": "2024-03-01T23:59:59.999999"})
    good = {"facts": [
        _fact("Alice met Bob", who="Alice, Bob", where="Paris", when="yesterday", why="to plan", entities=["Alice", {"text": "Bob"}, 7]),
        _fact("Bob flew home", fact_kind="event", occurred_start="2024-06-04T10:00:00Z", causal_relations=[{"target_index": 0, "relation_type": "caused_by"}, {"target_index": 5, "relation_type": "caused_by"}]),
        _fact("They went hiking last night", fact_kind="event", fact_type="assistant"),
        {"what": "N/A"},
    ]}
    add("retain.extract_facts_from_chunk", {"chunk": _TEXTS[2], "event_date": ev, "replies": [{"content": good, "input_tokens": 100, "output_tokens": 20}]})
    add("retain.extract_facts_from_chunk", {"chunk": _TEXTS[2], "event_date": ev, "replies": [{"content": {"result": []}}, {"content": good}]})
    drift = {"facts": [{"statement": "a", "kind": "world"}, {"claim": "b"}]}
    add("retain.extract_facts_from_chunk", {"chunk": _TEXTS[3], "event_date": ev, "replies": [{"content": drift}, {"content": drift}, {"content": drift}, {"content": drift}]})
    add("retain.extract_facts_from_chunk", {"chunk": _TEXTS[4], "replies": [{"content": "not json"}, {"content": []}, {"content": [_fact("ok")]}], "env": {"HINDSIGHT_API_RETAIN_LLM_MAX_RETRIES": "2"}})
    add("retain.extract_facts_from_chunk", {"chunk": "x", "replies": [{"content": {"facts": [_fact("a", causal_relations=[{"target_index": 0, "relation_type": "caused_by"}])]}}], "env": {"HINDSIGHT_API_RETAIN_EXTRACT_CAUSAL_LINKS": "false"}})
    add("retain.extract_facts_from_chunk", {"chunk": "x", "replies": []}, "OracleArgError")
    rels = [{"relation_type": "caused_by", "target_fact_index": t} for t in (0, 2, 3, -1, True, 1.0, "1", None)]
    add("retain.convert_causal_relations", {"relations": rels, "start": 10, "size": 3})
    add("retain.convert_causal_relations", {"relations": [], "start": 0, "size": 0})
    cr = lambda t: {"relation_type": "caused_by", "target_fact_index": t}  # noqa: E731
    add("retain.remap_causal_relations", {"relations_per_fact": [[], [cr(0)], [cr(0), cr(1)], [cr(2), cr(9)]], "retained_index_by_original": [0, None, 1, 2]})
    add("retain.remap_causal_relations", {"relations_per_fact": [[cr(-1)]], "retained_index_by_original": [0]})
    add(
        "retain.drop_committed_chunks",
        {
            "dropped": [1],
            "chunk_meta": [{"chunk_text": f"c{i}", "fact_count": 1, "content_index": 0, "chunk_index": i} for i in range(3)],
            "facts": [{"chunk_index": 0}, {"chunk_index": 1, "causal": [cr(0)]}, {"chunk_index": 2, "causal": [cr(1), cr(0)]}],
            "resolved_entities": [{"entity_id": "e1", "canonical_name": "Alice"}, {"entity_id": "e2", "canonical_name": "Bob"}, {"entity_id": "e3", "canonical_name": "Carol"}],
            "entity_to_unit": [["0", 0, None], ["1", 0, None], ["2", 0, "2024-01-01"]],
            "unit_to_entity_ids": {"0": ["e1"], "1": ["e2"], "2": ["e3"]},
            "semantic_ann_links": [["0", "u9", "semantic", 0.9, None], ["1", "u8", "semantic", 0.8, None], ["2", "u7", "semantic", 0.75, None]],
        },
    )

    # dates
    for s in ("2024-06-05", "2024-06-05T10:00:00", "2024-06-05T10:00:00Z", "2024-06-05T10:00:00.123456+05:30", "0001-01-01T00:00:00", "9999-12-31", "20240605T1000", "June 5", "2024-W23-3", "2024-06-05T24:00:00"):
        add("retain.parse_datetime", {"date_str": s, "default_tz": "fixed:+01:00"})
    add("retain.parse_datetime", {"date_str": "2024-06-05T10:00", "default_tz": "zone:Europe/Berlin"})
    for v in ("2024-06-05T10:00:00Z", "2024-06-05", "2024-06-05T10:00:00+0100", "0001-01-01T00:00:00+00:00"):
        add("retain.parse_datetime_flexible", {"value": v, "default_tz": "fixed:-03:00"}, "ValueError" if v.startswith("0001") else "ok")
    add("retain.parse_datetime_flexible", {"value": "nope"}, "ValueError")
    add("retain.parse_datetime_flexible", {"value": 5}, "TypeError")
    add("retain.parse_datetime_flexible", {"dt": "2024-06-05T10:00:00"})
    add(
        "retain.add_temporal_offsets",
        {"facts": [
            {"occurred_start": "2024-06-05T10:00:00+00:00", "mentioned_at": "2024-06-05T10:00:00Z"},
            {"occurred_start": {"$datetime": "2024-06-05T10:00:00.999999+02:00"}, "occurred_end": "2024-06-06T00:00:00"},
            {"mentioned_at": "2024-06-05T10:00:00"},
        ] + [{"mentioned_at": "2024-06-05T10:00:00+00:00"}] * 40},
    )
    add(
        "retain.augment_texts_with_dates",
        {"facts": [
            {"fact_text": "Hike", "occurred_start": "2024-06-05T10:00:00+00:00", "occurred_end": "2024-07-01T00:00:00+00:00", "entities": ["Bob", "alice", "Bob", "Émile"]},
            {"fact_text": "Talk", "mentioned_at": "0999-03-01T00:00:00"},
            {"fact_text": "Plain"},
            {"fact_text": "Same", "occurred_start": "2024-06-05T10:00:00+00:00", "occurred_end": "2024-06-05T10:00:00+00:00"},
        ]},
    )

    # writes
    add(
        "retain.insert_facts_params",
        {"document_id": "doc", "facts": [
            {"fact_text": "Alice met Bob\u0000", "embedding": [0.1, -2.5e-8, 3.4028234663852886e38, 1e-45], "occurred_start": "2024-06-05T10:00:00+00:00",
             "occurred_end": "2024-06-09T00:00:00+00:00", "mentioned_at": "2024-06-05T10:00:00+00:00", "context": "c", "metadata": {"k": "ü"},
             "tags": ["b", "a"], "observation_scopes": [["a"], ["b"]], "entities": ["Alice", "Bob"], "attachment_ids": ["x", "x", "y"]},
            {"fact_text": "No date", "embedding": [0.0], "observation_scopes": "shared", "document_id": "other", "chunk_id": "b_doc_0"},
            {"fact_text": "Year 999", "occurred_start": "0999-01-05T00:00:00+00:00", "mentioned_at": "0999-01-05T00:00:00+00:00"},
        ]},
    )
    for vals, form in (([0.1, 0.2, -0.3], "array_f"), ([0.1, 0.2, -0.3], "list"), ([], "array_f"), ([1e-40, 123456789.0, {"f64": "7ff0000000000000"}], "list"), ([0.333333343267, 1], "array_f")):
        add("retain.embedding_to_pgvector", {"values": vals, "form": form})
    add("retain.estimate_chunk_bytes", {"processed": [{"fact_text": "abc", "context": None, "embedding_dim": 1536}], "extracted": [{"fact_text": "abc", "context": "ctx"}], "chunk_meta": [{"chunk_text": "chunk"}, {"chunk_text": None}]})
    add("retain.estimate_chunk_bytes", {"processed": [], "extracted": [], "chunk_meta": []})

    # retain params and contents
    content_items = [
        {"content": "a", "context": "c", "event_date": {"$datetime": "2024-06-05T10:00:00+01:00"}, "metadata": {"k": "v"}, "tags": ["z", "a"], "document_id": "d", "entities": None, "update_mode": "append", "observation_scopes": "shared"},
        {"content": "b", "tags": ["m"], "event_date": None},
    ]
    add("retain.build_retain_params", {"contents": content_items, "document_tags": ["a", "q"]})
    add("retain.build_retain_params", {"contents": [{"content": "x", "event_date": None, "context": None}]})
    add("retain.build_retain_params", {"contents": [], "doc_contents": [[1, {"content": "y", "event_date": "2024-01-01", "tags": ["t"]}]]})
    add("retain.build_contents", {"contents": content_items + [{"content": "c"}, {"content": "d", "event_date": ""}, {"content": "e", "event_date": "2024-06-05T10:00:00"}], "document_tags": ["dt"], "default_tz": "zone:Europe/Berlin", "now": "2026-12-07T12:00:00+00:00"})
    add("retain.build_contents", {"contents": [{"content": "x", "event_date": "bad"}]}, "ValueError")
    for texts in ([], ["a"], ["a", "b"], ['[{"r": "u"}]', '[{"r": "a", "c": "ü"}]'], ['[{"r": "u"}]', "tail"], ["[1]", "[2]"], ['[{"a": 1}]', "[]"]):
        add("retain.join_document_parts", {"texts": texts})
        add("retain.merge_json_array_parts", {"texts": texts})
    add("retain.same_fields_but_content", {"contents": [{"content": "a", "tags": ["x"]}, {"content": "b", "tags": ["x"], "attachment_filenames": {"k": "f"}}]})
    add("retain.same_fields_but_content", {"contents": [{"content": "a", "metadata": {"n": 1}}, {"content": "b", "metadata": {"n": 1.0}}]})
    add("retain.same_fields_but_content", {"contents": [{"content": "a", "event_date": "2024-01-01"}, {"content": "b"}]})
    add("retain.is_strict_append_of_stored_document", {"stored_original_text": "abc", "full_document_body": "abc\x01d"})
    add("retain.is_strict_append_of_stored_document", {"stored_original_text": "abc", "full_document_body": "abc"})
    for idx, size in (([], 2), ([1, 3, 4, 5], 2), ([1, 3, 4], 2), ([0, 1], 0), ([2, 0, 1], -1), ([4, 5], 3)):
        add("retain.delta_batches", {"indices": idx, "batch_size": size})
    add("retain.chunks_moved_since_plan", {"stored": [[0, "a"], [1, "x"], [2, None], [3, "n"]], "planned": [[0, "a"], [1, "b"], [2, "c"]], "written": [[0, "a"], [1, "x"], [2, "y"], [3, "n"]]})
    add("retain.chunks_moved_since_plan", {"stored": [[5, None]], "planned": [], "written": []})
    add("retain.classify_chunk_diff", {"stored": [[0, "a"], [1, "b"], [3, "d"], [4, None]], "new_hashes": ["a", "x", "c"]})
    add("retain.build_delta_contents", {"contents": [["first", "ctx"], ["second", "other"]], "chunks": ["c0", "", "c2", "c3"], "to_process": [3, 1, 0]})
    _conv = [{"role": "user", "content": "hi"}, {"role": "assistant", "content": "continue"}, {"role": "user", "content": "long turn cut here"}]
    _body = json.dumps(_conv)
    for chunk, prev in (
        (json.dumps(_conv[1:]), json.dumps(_conv[:1])),
        (json.dumps([{"role": "user", "content": "cut here"}]), None),
        (json.dumps(_conv[1:2]), None),
        (json.dumps(_conv[2:]), json.dumps(_conv[:1])),
        (json.dumps(_conv[2:], ensure_ascii=False, indent=1), None),
        ("\n".join(json.dumps(e) for e in _conv[1:]), None),
        ("plain tail, end.", None),
        ("", None),
    ):
        add("retain.chunk_ends_body", {"body": _body, "chunk": chunk, "previous": prev})
    add("retain.chunk_ends_body", {"body": "Some prose. The end!", "chunk": "prose. The end", "previous": None})
    add("retain.chunk_ends_body", {"body": "Some prose. The end!", "chunk": "Some prose.", "previous": None})
    add("retain.chunk_ends_body", {"body": "\n".join(json.dumps(e) for e in _conv), "chunk": json.dumps(_conv[-1]), "previous": json.dumps(_conv[-2])})
    add("retain.chunk_ends_body", {"body": json.dumps([{"t": "Grüße ü"}]), "chunk": json.dumps([{"t": "Grüße ü"}], ensure_ascii=False), "previous": None})
    add("retain.build_delta_contents", {"contents": [], "chunks": ["c0"], "to_process": [0]})
    add("retain.assert_append_extends_stored_body", {"stored_original_text": "abc", "new_body": "abc\ndef"})
    add("retain.assert_append_extends_stored_body", {"stored_original_text": None, "new_body": "x"})
    add("retain.assert_append_extends_stored_body", {"stored_original_text": '[{"a": 1}]', "new_body": '[{"a": 1}, {"b": 2}]'})
    add("retain.assert_append_extends_stored_body", {"stored_original_text": '[{"a": 1}]', "new_body": '[{"a": true}, {"b": 2}]'}, "AppendWouldTruncateDocument")
    add("retain.assert_append_extends_stored_body", {"stored_original_text": '[{"a": 1, "a": 2}]', "new_body": '[{"a": 2}, {"b": 2}]'}, "AppendWouldTruncateDocument")
    add("retain.assert_append_extends_stored_body", {"stored_original_text": "abcdef", "new_body": "abc", "document_id": "doc"}, "AppendWouldTruncateDocument")

    # entities
    for name in ("  Acme\n\tCorp  ", "", "  X　Y\x1c", "İstanbul"):
        add("retain.normalize_entity_name", {"name": name})
    add("retain.store_entity_names", {"entities": [{"text": "Acme\nCorp"}, {"text": "acme corp"}, {"text": " "}, {"text": "x" * 513}, {"text": "x" * 512}]})
    add(
        "retain.prepare_entities_for_resolution",
        {"unit_ids": ["u1", "u2", "u3"], "sentences": ["s1", "s2", "s3"], "fact_dates": ["2024-06-05T10:00:00+00:00", None, "2024-01-01T00:00:00"],
         "llm_entities": [[{"text": "Acme\nCorp"}, {"text": "Acme Corp", "resolve": False}, {"text": "  "}, {"text": "Bob", "type": "PERSON"}], [], [{"text": "y" * 600}, {"text": "Zoë"}, 5]]},
    )
    add("retain.trigram_set_similarity", {"a": ["  a", " ab", "abc", "bc "], "b": ["  a", " ab", "abd"]})
    add("retain.trigram_set_similarity", {"a": [], "b": []})
    for x, y in (("corp", "corporation"), ("john", "jane"), ("são", "sao"), ("", "x")):
        add("retain.tokens_match", {"a": x, "b": y})
    for name in ("UA0123", "Python 3.10", "v4.0.0", "Room 101", "١٢٣ abc", "007.000.1"):
        add("retain.numbers_in", {"name": name})
    for x, y in (("John Smith", "Jane Smith"), ("Room 101", "Room 102"), ("Q3 earnings", "Q3 2024 earnings"), ("Nick", "Nicolas"), ("Python", "Python 3"), ("UA123", "UA124"), ("Dr John Richardson", "Dr J Richardson")):
        add("retain.tokens_are_compatible", {"a": x.lower(), "b": y.lower()})
    names = ["Wren 🎵", "Wren", "GPT-4", "GPT 4", "Acme Corporation", "Acme Corp", "Alice", "Alice Chen", "!!!", "John Smith", "Jane Smith"]
    add("retain.find_intrabatch_similar_pairs", {"names": names, "threshold": 0.5})
    add("retain.find_intrabatch_similar_pairs", {"names": [f"Acme Corporation Subsidiary {i:04d}" for i in range(30)], "threshold": 0.5})
    add("retain.find_intrabatch_similar_pairs", {"names": ["a"], "threshold": 0.5})
    rep = {n.lower(): n for n in names}
    add("retain.cluster_new_entity_names", {"rep_by_lower": rep, "count_by_lower": {k: (2 if k == "wren" else 1) for k in rep}, "pairs": [["Wren 🎵", "Wren"], ["GPT-4", "GPT 4"], ["Acme Corporation", "Acme Corp"], ["X", "Y"]]})
    cand = lambda i, n, d=None, c=1: [i, n, None, d, c]  # noqa: E731
    add(
        "retain.resolve_from_candidates",
        {
            "entities_data": [
                {"text": "Alice", "nearby_entities": [{"text": "Alice"}, {"text": "Bob"}], "event_date": "2024-06-05T10:00:00+00:00"},
                {"text": "Bob", "nearby_entities": [{"text": "Alice"}, {"text": "Bob"}]},
                {"text": "Jane Smith", "nearby_entities": []},
                {"text": "Wren 🎵"},
                {"text": "Wren"},
                {"text": "Acme Corp", "resolve": False},
                {"text": "Dr Waler"},
            ],
            "unit_event_date": "2024-06-05T10:00:00",
            "all_candidates": {
                "Alice": [cand("e-alice", "Alice", "2024-06-03T10:00:00+00:00", 4), cand("e-alicec", "Alice Chen")],
                "Bob": [cand("e-bobby", "Bobby", "2024-06-05T00:00:00")],
                "Jane Smith": [cand("e-john", "John Smith", "2024-06-05T10:00:00+00:00")],
                "Acme Corp": [cand("e-acme", "ACME CORP")],
                "Dr Waler": [cand("e-wall", "Dr Wall", "2024-06-04T10:00:00+00:00")],
            },
            "cooccurrence_map": {"e-bobby": ["alice"], "e-alice": ["bob"]},
            "cooccurrence_degrees": {"alice": 4, "bob": 1},
            "existing": ["acme corp"],
        },
    )
    add(
        "retain.resolve_from_candidates",
        {
            "entities_data": [{"text": "topic:empathy"}, {"text": "topic empathy"}, {"text": "Room 101"}, {"text": "Room 102"}],
            "all_candidates": {"topic:empathy": [cand("e-l", "topic:empathy")], "topic empathy": [cand("e-l", "topic:empathy")], "Room 101": [cand("e-r", "Room 102")]},
            "entity_labels": [{"key": "topic", "description": "t", "type": "value", "values": [{"value": "empathy", "description": "e"}]}],
            "intrabatch_merge_similarity": 0.4,
        },
    )

    # links
    units = [[f"u{i}", f"2024-06-05T{10 + i // 4:02d}:{(i * 7) % 60:02d}:00+00:00", "world" if i % 3 else "experience"] for i in range(30)]
    units.append(["u-none", None, "world"])
    units.append(["u-naive", "2024-06-05T10:00:00", "world"])
    add("retain.within_batch_temporal_links", {"units": units, "time_window_hours": 24})
    add("retain.within_batch_temporal_links", {"units": units, "time_window_hours": 1, "max_per_unit": 3})
    add("retain.within_batch_temporal_links", {"units": [["a", "2024-06-05T10:00:00+00:00", "world"]], "time_window_hours": 24})
    links = [[f"u{i % 4}", f"v{i}", "temporal", round(0.3 + (i % 7) * 0.1, 2), None] for i in range(60)]
    add("retain.cap_links_per_unit", {"links": links})
    add("retain.cap_links_per_unit", {"links": links, "max_per_unit": 2})
    add("retain.cap_links_per_unit", {"links": []})
    add("retain.lock_order_key", {"links": [["b", "a", "entity", 1.0, "e2"], ["a", "b", "entity", 1.0, None], ["a", "b", "semantic", 0.8, None], ["a", "a", "temporal", 1.0, "e1"]]})
    embs = [[1.0, 0.0, 0.0], [0.99, 0.1, 0.0], [0.0, 1.0, 0.0], [0.7, 0.7, 0.0], [0.0, 0.0, 0.0], [{"f64": "7ff8000000000000"}, 1.0, 0.0], [0.71, 0.7, 0.01]]
    ids = [f"u{i}" for i in range(len(embs))]
    add("retain.compute_semantic_links_within_batch", {"unit_ids": ids, "embeddings": embs, "threshold": 0.7})
    add("retain.compute_semantic_links_within_batch", {"unit_ids": ids, "embeddings": embs, "threshold": 0.5, "top_k": 1})
    add("retain.compute_semantic_links_within_batch", {"unit_ids": ["a"], "embeddings": [[1.0]], "threshold": 0.7})
    rel = lambda t, i: {"relation_type": t, "target_fact_index": i}  # noqa: E731
    per_fact = [[rel("caused_by", 1), rel("causes", 2)], [], [rel("caused_by", 2), rel("caused_by", 0), rel("caused_by", 5), rel("caused_by", -1)]]
    add("retain.causal_links", {"unit_ids": ["u2", "u1", "u0"], "relations_per_fact": per_fact})
    add("retain.causal_links", {"unit_ids": ["u2", "u1", "u0"], "relations_per_fact": per_fact, "taxonomy": "legacy"})
    add("retain.causal_links", {"unit_ids": ["u0"], "relations_per_fact": [[], [rel("caused_by", 0)]]}, expect="IndexError")

    # MockLLM fact tables on retain-shaped prompts (mock.build_mock_facts is registered in oracle_fns)
    for text in (_TEXTS[2], _TEXTS[3], _TEXTS[4], long_text[:2000]):
        add("mock.build_mock_facts", {"messages": [{"role": "system", "content": "s"}, {"role": "user", "content": f"Extract facts.\n\nContent:\n{text}"}]})

    # scan chunking
    session = '{"role": "user", "content": "Fix the build"}\n\n{"role": "assistant", "content": "Done", "timestamp": "2026-01-02T03:04:05Z"}\n'
    add("retain.scan_turn_lines", {"content": session})
    add("retain.scan_turn_lines", {"content": '[{"content": "hi"}, {"role": "user", "content": ["a", "b"]}]'})
    add("retain.scan_turn_lines", {"content": "plain prose"})
    add("retain.scan_parse_turns", {"lines": ['{"role": "user", "content": "Fix   the build\\nrule"}',
                                              '{"content": "ok\\nrule", "timestamp": "2026-01-02T03:04:05Z"}']})
    work = [["user", "Fix the build", ""], ["assistant", "Trying make", ""], ["user", "Still red", ""],
            ["assistant", "Fixed the import", "2026-01-02T03:04:05Z"], ["user", "Green now, thanks", ""],
            ["user", "Next: update the docs", ""], ["assistant", "Docs  updated", ""], ["user", "Looks good", ""]]
    add("retain.scan_outline", {"turns": work, "first_id": 3})
    add("retain.scan_pieces_from_starts", {"turns": work, "starts": [3, 5, 9]})
    add("retain.scan_split_validate", {"value": {"starts": [0, 5]}})
    add("retain.scan_split_validate", {"value": {"starts": ["x"]}})
    add("retain.scan_related_validate", {"value": {}})
    add("retain.scan_related_validate", {"value": {"turns": ["2", 1]}})
    add("retain.scan_related_context", {"earlier": session, "content": '{"role": "user", "content": "still red"}', "turns": [1, 0, 1, 9]})
    add("retain.scan_related_context", {"earlier": "plain prose", "content": session, "turns": [0]})
    add("retain.scan_split_pieces", {"turns": work, "starts": [[5]]})
    add("retain.scan_split_pieces", {"turns": work[:3], "starts": []})
    for chunking, mode in (("scan", "concise"), ("scan", "chunks"), ("fixed", "concise")):
        add("retain.scan_reads_whole_document", {"chunking": chunking, "mode": mode, "batch": False, "content": session})
    return out


def _fx_chunks(text, max_chars):
    return _fx().chunk_text(text, max_chars)
