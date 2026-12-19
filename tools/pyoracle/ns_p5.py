"""Phase-5 oracle functions (plan P5.2): reflect, structured documents, mental models, pages, MCP.

Namespaces: reflect.* (tools_via_schema, presentation, agent helpers, history split, structured
response), doc.* (structured_doc, delta_ops, retractions), mm.* (mental-model helpers of the
engine), pages.* (page_markdown, snippet, store RRF), mcp.* (build_content_dict, tolerant args).

Datetime arguments are ISO strings or oracle_fns component objects. Tool call ids that Python
draws from uuid4 come back with the 12 random hex digits as zeros. `generators()` gives the
random-input generator per function for `selftest.py --registry p5`.
"""

import asyncio
import json
import types

from oracle_fns import OracleArgError, _arg, _datetime, _hs, _tz, decode_tags, fn

_ZERO_HEX = "0" * 12


def _dt_or_none(v):
    return None if v is None else _datetime(v)


def _tvs():
    return _hs("engine.providers.tools_via_schema")


def _choice(spec):
    li = _hs("engine.llm_interface")
    if not isinstance(spec, dict):
        raise OracleArgError("tool_choice must be an object")
    return li.LLMToolChoice(mode=li.LLMToolChoiceMode(_arg(spec, "mode", str)), function_name=spec.get("function_name"))


def _list(a, key):
    v = _arg(a, key, list)
    return v


def _doc(v):
    return _hs("engine.reflect.structured_doc").StructuredDocument.model_validate(v)


def _dump(m):
    return m.model_dump(mode="json")


# ---- reflect.*: tools_via_schema -----------------------------------------------------------


@fn("reflect.tvs_response_schema")
def _tvs_response_schema(a):
    held = _tvs().response_schema(_list(a, "tools"), _choice(_arg(a, "tool_choice")))
    return {"name": held.name, "schema": held.schema}


@fn("reflect.tvs_turn_request")
def _tvs_turn_request(a):
    return _tvs().turn_request(_list(a, "tools"), _choice(_arg(a, "tool_choice")), as_call=bool(a.get("as_call", False)))


def _calls(a):
    m = _tvs()
    calls = m.calls_from_reply(_arg(a, "content", str), _list(a, "tools"), _choice(_arg(a, "tool_choice")))
    for c in calls:
        c.id = c.id[:-12] + _ZERO_HEX
    return calls


@fn("reflect.tvs_calls_from_reply")
def _tvs_calls_from_reply(a):
    return [_dump(c) for c in _calls(a)]


@fn("reflect.tvs_reply_violation")
def _tvs_reply_violation(a):
    """The calls_from_reply → reply_violation pair the tool-call turn runs on one reply."""
    return _tvs().reply_violation(a.get("content"), _calls(a), _list(a, "tools"))


@fn("reflect.tvs_native_call_reply")
def _tvs_native_call_reply(a):
    m = _tvs()
    fmt = m.schema_format(m.ResponseSchema(name="next_call", schema={})) if a.get("schema_format", True) else dict
    return m.native_call_reply(fmt, _arg(a, "tool_calls"))


@fn("reflect.tvs_as_text_messages")
def _tvs_as_text_messages(a):
    return _tvs().as_text_messages(_list(a, "messages"), _list(a, "tools"), keep_parts=bool(a.get("keep_parts", False)))


@fn("reflect.tvs_with_cached_turn_request")
def _tvs_with_cached_turn_request(a):
    return _tvs().with_cached_turn_request(_list(a, "messages"), _arg(a, "request", str))


# ---- reflect.*: presentation ---------------------------------------------------------------


def _presenter(tz, text_only=False):
    p = _hs("engine.reflect.presentation")
    return p.ToolResultPresenter(_tz(tz) if tz is not None else p.UTC, text_only=bool(text_only))


@fn("reflect.compact_timestamp")
def _compact_timestamp(a):
    p = _hs("engine.reflect.presentation")
    tz = a.get("tz")
    return p.compact_timestamp(a.get("value"), _tz(tz) if tz is not None else p.UTC)


def _present_op(pr, op):
    if not isinstance(op, dict):
        raise OracleArgError("op must be an object")
    kind = op.get("op")
    if kind == "present":
        return pr.present(op.get("output"))
    if kind == "resolve":
        return pr.resolve(op.get("value"))
    if kind == "resolve_text":
        return pr.resolve_text(_arg(op, "text", str))
    if kind == "drop_unseen_ids":
        return pr.drop_unseen_ids(_arg(op, "text", str))
    if kind == "see":
        pr.see(_arg(op, "text", str))
        return None
    if kind == "alias":
        return pr.alias(_arg(op, "raw_id", str), _arg(op, "prefix", str))
    if kind == "aliases":
        return pr.aliases(_arg(op, "prefix", str))
    raise OracleArgError(f"unknown op {kind!r}")


@fn("reflect.present")
def _present(a):
    """Run ops against one ToolResultPresenter; one result per op."""
    pr = _presenter(a.get("tz"))
    return [_present_op(pr, op) for op in _list(a, "ops")]


def _presenter_state(pr):
    return {
        "alias_by_id": sorted([k, v] for k, v in pr._alias_by_id.items()),
        "id_by_alias": sorted([k, v] for k, v in pr._id_by_alias.items()),
        "counters": sorted([k, v] for k, v in pr._counters.items()),
        "shown": sorted(list(k) for k in pr._shown),
        "seen": sorted(pr._seen_uuids),
    }


@fn("reflect.present_steps")
def _present_steps(a):
    """reflect.present step by step: each op's result as json.dumps(default=str, ensure_ascii=False) (the prompt
    bytes), or its exception as [class, str], and the presenter state after the op. The input is dumped again after
    each op, so a mutation shows."""
    pr = _presenter(a.get("tz"), a.get("text_only", False))
    out = []
    for op in _list(a, "ops"):
        before = json.dumps(op, ensure_ascii=False)
        try:
            res, err = json.dumps(_present_op(pr, op), default=str, ensure_ascii=False), None
        except OracleArgError:
            raise
        except Exception as e:  # noqa: BLE001
            res, err = None, [type(e).__name__, str(e)]
        out.append({"result": res, "error": err, "mutated": json.dumps(op, ensure_ascii=False) != before, "state": _presenter_state(pr)})
    return out


def _tools_mod():
    return _hs("engine.reflect.tools")


@fn("reflect.prune_nulls")
def _prune_nulls(a):
    return json.dumps(_tools_mod()._prune_nulls(_arg(a, "d", dict)), ensure_ascii=False)


@fn("reflect.drop_unread_fields")
def _drop_unread_fields(a):
    return json.dumps(_tools_mod()._drop_unread_fields(_arg(a, "d", dict)), ensure_ascii=False)


# ---- reflect.*: agent helpers -------------------------------------------------------------


def _agent():
    return _hs("engine.reflect.agent")


@fn("reflect.resolve_tool_arg_ceiling")
def _resolve_tool_arg_ceiling(a):
    return _agent()._resolve_tool_arg_ceiling(_arg(a, "remaining", int, None), _arg(a, "concurrent", int))


@fn("reflect.with_cited_handles")
def _with_cited_handles(a):
    """`counts` hands out that many aliases per prefix (f, o, p, c) before the tools are limited."""
    pr = _presenter(None)
    for prefix, n in sorted(_arg(a, "counts", dict, {}).items()):
        for i in range(n):
            pr.alias(f"{prefix}-raw-{i}", prefix)
    return _agent()._with_cited_handles(_list(a, "tools"), pr)


@fn("reflect.count_messages_tokens")
def _count_messages_tokens(a):
    return _agent()._count_messages_tokens(_list(a, "messages"))


_EXC = {"Exception": Exception, "ValueError": ValueError, "RuntimeError": RuntimeError, "TimeoutError": TimeoutError}


@fn("reflect.is_context_overflow_error")
def _is_context_overflow_error(a):
    cls = _EXC.get(a.get("cls", "Exception"))
    if cls is None:
        raise OracleArgError("cls must be one of " + ", ".join(sorted(_EXC)))
    return _agent()._is_context_overflow_error(cls(_arg(a, "message", str)))


@fn("reflect.split_context_history")
def _split_context_history(a):
    return _hs("engine.reflect.prompts").split_context_history(_list(a, "context_history"), _arg(a, "max_context_tokens", int))


class _FakeLLM:
    def __init__(self, reply):
        self.reply = reply
        self.kwargs = None

    async def call(self, **kw):
        self.kwargs = kw
        usage = types.SimpleNamespace(input_tokens=11, output_tokens=7, cached_tokens=0, thoughts_tokens=0)
        if isinstance(self.reply, dict) and set(self.reply) == {"$raise"}:
            raise _EXC.get(self.reply["$raise"].get("cls"), Exception)(self.reply["$raise"].get("msg", ""))
        return types.SimpleNamespace(content=self.reply, usage=usage)


@fn("reflect.structured_output")
def _structured_output(a):
    """One reflect structured-output pass against a canned reply.

    Returns the request it made (messages, the StructuredResponse model's JSON schema, the
    call settings) and the StructuredOutputResult. `reply` {"$raise": {cls, msg}} fails the call.
    """
    llm = _FakeLLM(a.get("reply"))
    result = asyncio.run(
        _agent()._generate_structured_output(
            _arg(a, "answer", str), _arg(a, "response_schema", dict), llm, "oracle", max_tokens=_arg(a, "max_tokens", int, None)
        )
    )
    req = None
    if llm.kwargs is not None:
        kw = llm.kwargs
        req = {
            "messages": kw["messages"],
            "response_format_name": kw["response_format"].__name__,
            "response_format_schema": kw["response_format"].model_json_schema(),
            "scope": kw["scope"],
            "strict_schema": kw["strict_schema"],
            "temperature": kw["temperature"],
            "max_completion_tokens": kw["max_completion_tokens"],
            "max_retries": kw["max_retries"],
            "skip_validation": kw["skip_validation"],
        }
    return {"request": req, "result": _dump(result)}


# ---- doc.*: structured_doc -----------------------------------------------------------------


def _sd():
    return _hs("engine.reflect.structured_doc")


@fn("doc.slugify_heading")
def _slugify_heading(a):
    return _sd().slugify_heading(_arg(a, "heading", str))


@fn("doc.make_unique_id")
def _make_unique_id(a):
    return _sd().make_unique_id(_arg(a, "base", str), set(_arg(a, "existing", list, [])))


@fn("doc.make_block_id")
def _make_block_id(a):
    return _sd().make_block_id(_arg(a, "text", str), set(_arg(a, "existing", list, [])))


@fn("doc.normalize_block_text")
def _normalize_block_text(a):
    return _sd().normalize_block_text(_arg(a, "text", str))


@fn("doc.render_section")
def _render_section(a):
    return _sd().render_section(_sd().Section.model_validate(_arg(a, "section", dict)))


@fn("doc.render_document")
def _render_document(a):
    return _sd().render_document(_doc(_arg(a, "document", dict)))


@fn("doc.split_markdown")
def _split_markdown(a):
    return _dump(_sd().split_markdown(_arg(a, "markdown", str)))


@fn("doc.promote_embedded_headings")
def _promote_embedded_headings(a):
    reserved = set(_arg(a, "reserved_ids", list, []))
    doc = _sd().promote_embedded_headings(_doc(_arg(a, "document", dict)), reserved)
    return {"document": _dump(doc), "reserved_ids": sorted(reserved)}


@fn("doc.document_from_sections")
def _document_from_sections(a):
    return _dump(_sd().document_from_sections(_arg(a, "payload")))


@fn("doc.canonical_document")
def _canonical_document(a):
    return _dump(_sd().canonical_document(_arg(a, "markdown", str)))


@fn("doc.structured_document_from_stored")
def _structured_document_from_stored(a):
    return _dump(_sd().structured_document_from_stored(a.get("stored"), _arg(a, "markdown", str)))


@fn("doc.model_dump_json")
def _model_dump_json(a):
    """model_dump_json() of a StructuredDocument, or of canonical_document(markdown)."""
    if "markdown" in a:
        return _sd().canonical_document(_arg(a, "markdown", str)).model_dump_json()
    return _doc(_arg(a, "document", dict)).model_dump_json()


# ---- doc.*: delta_ops ----------------------------------------------------------------------


def _do():
    return _hs("engine.reflect.delta_ops")


@fn("doc.delta_operation_list_schema")
def _delta_operation_list_schema(a):
    return _do().DeltaOperationList.model_json_schema()


@fn("doc.parse_delta_operation_list")
def _parse_delta_operation_list(a):
    return [_dump(op) for op in _do().parse_delta_operation_list(a.get("raw")).operations]


@fn("doc.delta_rejected")
def _delta_rejected(a):
    """The per-operation rejections a refused reply carries (DeltaOperationsInvalidError.rejected)."""
    try:
        _do().parse_delta_operation_list(a.get("raw"))
    except _do().DeltaOperationsInvalidError as e:
        return [{"index": r.index, "op": r.op, "error": r.error} for r in e.rejected]
    return None


@fn("doc.delta_correction")
def _delta_correction(a):
    """The decision request_delta_operations makes on its first reply: accept, or the correction turn."""
    m = _do()
    document = _doc(a["document"]) if a.get("document") is not None else None
    try:
        op_list = m.parse_delta_operation_list(a.get("raw"))
    except (ValueError, TypeError) as exc:
        rejected = exc.rejected if isinstance(exc, m.DeltaOperationsInvalidError) else []
        return {"accepted": None, "correction": m._correction_prompt(exc, rejected)}
    accepted = [_dump(op) for op in op_list.operations]
    if document is None or not op_list.operations:
        return {"accepted": accepted, "correction": None}
    outcome = m.apply_operations(document, op_list.operations)
    unreachable = [e for e in outcome.skipped if m._is_bad_reference(e)] if outcome.applied else outcome.skipped
    if not unreachable:
        return {"accepted": accepted, "correction": None}
    return {"accepted": None, "correction": m._unreachable_correction_prompt(unreachable, document, any_applied=bool(outcome.applied))}


@fn("doc.correction_prompt")
def _correction_prompt(a):
    m = _do()
    err = _arg(a, "error", dict)
    exc = _EXC.get(err.get("cls", "ValueError"), ValueError)(err.get("msg", ""))
    rejected = [m.RejectedOperation(index=r["index"], op=r.get("op"), error=r["error"]) for r in _arg(a, "rejected", list, [])]
    return m._correction_prompt(exc, rejected)


@fn("doc.unreachable_correction_prompt")
def _unreachable_correction_prompt(a):
    return _do()._unreachable_correction_prompt(
        _arg(a, "skipped", list), _doc(_arg(a, "document", dict)), any_applied=bool(_arg(a, "any_applied", bool))
    )


@fn("doc.apply_operations")
def _apply_operations(a):
    m = _do()
    ops = [m._OPERATION_ADAPTER.validate_python(op) for op in _arg(a, "operations", list)]
    return _dump(m.apply_operations(_doc(_arg(a, "document", dict)), ops))


# ---- doc.*: retractions --------------------------------------------------------------------


def _rt():
    return _hs("engine.reflect.retractions")


@fn("doc.based_on_fact_ids")
def _based_on_fact_ids(a):
    return _rt().based_on_fact_ids(a.get("based_on"))


@fn("doc.partition_retracted")
def _partition_retracted(a):
    g = _rt().partition_retracted(a.get("based_on"), set(_arg(a, "live_ids", list, [])))
    return {"facts": g.facts, "cited_count": g.cited_count, "ids": sorted(g.ids), "unresolvable": g.unresolvable, "truthy": bool(g)}


@fn("doc.prune_based_on")
def _prune_based_on(a):
    return _rt().prune_based_on(a.get("based_on"), set(_arg(a, "drop_ids", list, [])))


@fn("doc.drop_ids_from_text")
def _drop_ids_from_text(a):
    return _rt()._drop_ids_from_text(_arg(a, "text", str), set(_arg(a, "drop_ids", list)))


@fn("doc.drop_inline_citations")
def _drop_inline_citations(a):
    return _dump(_rt().drop_inline_citations(_doc(_arg(a, "document", dict)), set(_arg(a, "drop_ids", list))))


# ---- mm.*: mental-model helpers ------------------------------------------------------------


def _me():
    return _hs("engine.memory_engine")


def _tag_groups(v):
    if v is None:
        return None
    from pydantic import TypeAdapter

    adapter = TypeAdapter(_hs("engine.search.tags").TagGroup)
    return [adapter.validate_python(g) for g in v]


@fn("mm.merge_trigger")
def _merge_trigger(a):
    me = _me().MemoryEngine
    self = types.SimpleNamespace(PAGE_DEFAULT_TRIGGER=dict(me.PAGE_DEFAULT_TRIGGER))
    return me._merge_trigger(self, a.get("trigger"), a.get("base"))


@fn("mm.resolve_refresh_tag_filtering")
def _resolve_refresh_tag_filtering(a):
    return _me()._resolve_refresh_tag_filtering(a.get("model_tags"), _arg(a, "trigger", dict))


@fn("mm.scope_mental_model_trigger")
def _scope_mental_model_trigger(a):
    return _me()._scope_mental_model_trigger(a.get("trigger"), _tag_groups(a.get("tag_scope")))


@fn("mm.mental_model_stale_scope")
def _mental_model_stale_scope(a):
    return _me()._mental_model_stale_scope(
        key=_arg(a, "key", str),
        tags=a.get("tags"),
        trigger=a.get("trigger"),
        last_memory_seen_at=_dt_or_none(a.get("last_memory_seen_at")),
        last_refreshed_at=_dt_or_none(a.get("last_refreshed_at")),
    )


def _tool_trace(a):
    rm = _hs("engine.response_models")
    return [rm.ToolCallTrace.model_validate(t) for t in _arg(a, "tool_trace", list)]


@fn("mm.count_retrieved_facts")
def _count_retrieved_facts(a):
    return _me()._count_retrieved_facts(_tool_trace(a))


@fn("mm.summarize_refresh_tool_calls")
def _summarize_refresh_tool_calls(a):
    return _me()._summarize_refresh_tool_calls(_tool_trace(a), _dt_or_none(a.get("created_after")))


@fn("mm.operation_details")
def _operation_details(a):
    return _me()._operation_details(_arg(a, "operation_type", str), _arg(a, "result_metadata", dict))


@fn("mm.delta_failure_reason")
def _delta_failure_reason(a):
    return _me()._delta_failure_reason(a.get("fallback"))


@fn("mm.scope_watermark")
def _scope_watermark(a):
    """_mental_model_scope_watermark with its three reads stubbed: the row's
    COALESCE(last_memory_seen_at, last_refreshed_at) is `current`, the store's newest reading `newest`,
    its open-writes floor `floor`."""
    from unittest import mock

    me = _me()
    current, newest = _dt_or_none(a.get("current")), _dt_or_none(a.get("newest"))
    floor = _dt_or_none(a.get("floor"))

    class _Conn:
        async def fetchval(self, *args):
            return current

    class _Acquire:
        async def __aenter__(self):
            return _Conn()

        async def __aexit__(self, *exc):
            return False

    class _Store:
        async def open_writes_floor(self, **kw):
            return floor

        async def newest_memory_updated_at(self, **kw):
            return newest

    async def _backend():
        return None

    tf = me.RefreshTagFiltering(tags=None, tags_match="any", tag_groups=None)
    with mock.patch.object(me, "acquire_with_retry", lambda backend: _Acquire()), mock.patch.object(
        _hs("engine.memories"), "get_memories", lambda: _Store()
    ):
        return asyncio.run(
            me.MemoryEngine._mental_model_scope_watermark(
                types.SimpleNamespace(_get_backend=_backend), "b", "m", tf, None, newest or current, None
            )
        )


@fn("difflib.unified_diff_text")
def _unified_diff_text(a):
    """The dry-run diff: unified_diff of the two texts' splitlines, current -> preview, joined by newlines."""
    import difflib

    return "\n".join(
        difflib.unified_diff(
            _arg(a, "current", str).splitlines(),
            _arg(a, "preview", str).splitlines(),
            fromfile="current",
            tofile="preview",
            lineterm="",
        )
    )


@fn("mm.resolve_min_refresh_interval")
def _resolve_min_refresh_interval(a):
    me = _me().MemoryEngine
    return me._resolve_min_refresh_interval(None, a.get("trigger"), _arg(a, "bank_config", dict))


@fn("mm.refresh_due_at")
def _refresh_due_at(a):
    import datetime as _dt

    last = _datetime(_arg(a, "last", str))
    try:
        return (last + _dt.timedelta(seconds=_arg(a, "interval", int))).isoformat()
    except OverflowError as e:
        return {"OverflowError": str(e)}


REFRESH_MODELS = (
    "RefreshMentalModelOperationDetails",
    "MentalModelRefreshScope",
    "MentalModelRefreshWindow",
    "MentalModelFactCounts",
    "MentalModelDeltaOperations",
    "MentalModelRetraction",
    "MentalModelTraceToolCall",
    "MentalModelRefreshTrace",
    "MentalModelDryRunRefreshResult",
)


@fn("mm.refresh_model_dump")
def _refresh_model_dump(a):
    """model_dump(mode="json") of a mental_model_refresh model validated from value (decode_tags)."""
    name = _arg(a, "cls", str)
    if name not in REFRESH_MODELS:
        raise OracleArgError(f"unknown refresh model {name!r}")
    cls = getattr(_hs("engine.mental_model_refresh"), name)
    return cls.model_validate(decode_tags(_arg(a, "value", dict))).model_dump(mode="json")


# ---- pages.* -------------------------------------------------------------------------------


def _pm():
    return _hs("engine.page_markdown")


@fn("pages.page_type")
def _page_type(a):
    return _pm().page_type(a.get("tags"))


@fn("pages.frontmatter")
def _frontmatter(a):
    return _pm().frontmatter(decode_tags(_arg(a, "mm", dict)))


@fn("pages.render_frontmatter")
def _render_frontmatter(a):
    return _pm().render_frontmatter(decode_tags(_arg(a, "fm", dict)))


@fn("pages.render_document")
def _pages_render_document(a):
    return _pm().render_document(decode_tags(_arg(a, "mm", dict)), notice_when_empty=bool(a.get("notice_when_empty", False)))


@fn("pages.page_filename")
def _page_filename(a):
    return {"page": _pm().page_filename(_arg(a, "page_id", str)), "log": _pm().log_filename(_arg(a, "page_id", str))}


@fn("pages.render_index")
def _render_index(a):
    return _pm().render_index(decode_tags(_arg(a, "nodes", list)))


@fn("pages.render_log")
def _render_log(a):
    return _pm().render_log(decode_tags(_arg(a, "mm", dict)), decode_tags(_arg(a, "history", list)))


@fn("pages.page_snippet")
def _page_snippet(a):
    return _me()._page_snippet(a.get("content"))


@fn("pages.page_index_text")
def _page_index_text(a):
    return _me()._page_index_text(a.get("name"), a.get("content"))


@fn("pages.store_rrf")
def _store_rrf(a):
    """The store-owned search path: hydrated rows ranked by the store's order, scored by single-arm RRF."""
    me = _me()
    order = {mid: i for i, mid in enumerate(_arg(a, "matches", list))}
    out = [
        {"id": r["id"], "mental_model_id": r["mental_model_id"], "score": me._PAGE_RRF_NORM / (me._PAGE_RRF_K + 1 + order[r["mental_model_id"]])}
        for r in _arg(a, "rows", list)
        if r["mental_model_id"] in order
    ]
    out.sort(key=lambda d: order[d["mental_model_id"]])
    return out[: _arg(a, "limit", int)]


@fn("pages.score_float")
def _score_float(a):
    """The Postgres search paths' score: the SQL numeric as asyncpg hands it back, through float()."""
    import decimal

    from oracle_fns import _f64_bits

    v = a.get("score")
    return {"f64": _f64_bits(float(decimal.Decimal(v)) if v is not None else 0.0)}


@fn("pages.page_rows_in_tag_scope")
def _page_rows_in_tag_scope(a):
    return _me()._page_rows_in_tag_scope(_arg(a, "rows", list), _tag_groups(_arg(a, "tag_scope", list)))


@fn("pages.prune_page_rows")
def _prune_page_rows(a):
    f = _arg(a, "tag_filter", dict)
    tf = _me().PageTagFilter(tags=f.get("tags"), tags_match=f.get("tags_match", "any"), tag_groups=_tag_groups(f.get("tag_groups")))
    return _me()._prune_page_rows(_arg(a, "rows", list), tf)


@fn("pages.page_tree_sort")
def _page_tree_sort(a):
    rows = _arg(a, "rows", list)
    key = _me()._page_tree_sort_key
    return {"keys": [list(key(r)) for r in rows], "sorted": sorted(rows, key=key)}


# ---- mcp.* ---------------------------------------------------------------------------------


@fn("mcp.build_content_dict")
def _build_content_dict(a):
    kw = {k: a[k] for k in ("timestamp", "tags", "metadata", "document_id", "strategy", "update_mode") if k in a}
    content, err = _hs("mcp_tools").build_content_dict(_arg(a, "content", str), _arg(a, "context", str), **kw)
    return {"content": content, "error": err}


@fn("mcp.tolerant_arguments")
def _tolerant_arguments(a):
    """The argument rewrite _make_tools_tolerant puts in front of each tool's run()."""
    m = _hs("api.mcp")
    properties = _arg(a, "parameters", dict).get("properties", {})
    allowed = set(properties.keys())
    array_params, object_params = set(), set()
    for name, schema in properties.items():
        m._collect_coercible_types(schema, name, array_params, object_params)
    arguments = _arg(a, "arguments", dict)
    if set(arguments.keys()) - allowed:
        arguments = {k: v for k, v in arguments.items() if k in allowed}
    return m._coerce_string_json(arguments, array_params, object_params)


from p5gen import generators, seeds  # noqa: E402,F401
