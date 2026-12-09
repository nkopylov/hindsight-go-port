"""llmtrace.* oracle functions for the llm_requests writer (plan phase 2, P2.12).

llmtrace.record drives the real LLMTraceRecorder over a scripted run: uuid4 hands out the given
ids in order, datetime.now returns each step's ended_at, the flush timer never fires (rows leave
the buffer at 500 or at a flush step), and the pool is a fake whose connection keeps every
statement it is given. JSON values travel as JSON texts so key order and non-finite floats survive.
"""

import asyncio
import datetime as _dt
import json
import types
import uuid

from oracle_fns import OracleArgError, _arg, _float, _hs, fn


def _loads_opt(a, key):
    text = _arg(a, key, str, None)
    return None if text is None else json.loads(text)


def _iso(v):
    return v.isoformat() if isinstance(v, _dt.datetime) else v


def _param(v):
    if isinstance(v, uuid.UUID):
        return str(v)
    return _iso(v)


class _Conn:
    def __init__(self, log):
        self.log = log

    async def executemany(self, query, rows):
        self.log.append({"kind": "executemany", "query": query, "rows": [[_param(x) for x in r] for r in rows]})

    async def execute(self, query, *args):
        self.log.append({"kind": "execute", "query": query, "args": [_param(x) for x in args]})


class _Acquire:
    def __init__(self, conn):
        self.conn = conn

    async def __aenter__(self):
        return self.conn

    async def __aexit__(self, *exc):
        return False


class _Pool:
    _wraps_backend = True

    def __init__(self, log):
        self.conn = _Conn(log)

    def acquire(self):
        return _Acquire(self.conn)


def _error(spec):
    if spec is None:
        return None
    cls = type(_arg(spec, "class", str), (Exception,), {})
    return cls(_arg(spec, "msg", str))


def _trace(lt, spec, contexts):
    if spec is None:
        return None
    trace_id = _arg(spec, "trace_id", str)
    ctx = contexts.get(trace_id)
    if ctx is None:
        ctx = lt.LLMTraceContext(
            bank_id=_arg(spec, "bank_id", str, None),
            operation=_arg(spec, "operation", str, None),
            metadata=_loads_opt(spec, "metadata_json") or {},
            trace_id=trace_id,
            operation_span_id=_arg(spec, "operation_span_id", str, None),
        )
        ctx.created_memory_ids.extend(_arg(spec, "created", list, None) or [])
        ctx.source_memory_ids.extend(_arg(spec, "source", list, None) or [])
        contexts[trace_id] = ctx
    return ctx


async def _run(a):
    lt = _hs("engine.llm_trace")
    tracing = _hs("tracing")
    sc = _hs("schema_context")
    uuids = iter(_arg(a, "uuids", list))
    clock = {"now": None, "mono": iter(())}

    class _DT(_dt.datetime):
        @classmethod
        def now(cls, tz=None):
            return clock["now"]

    def _uuid4():
        try:
            return uuid.UUID(next(uuids))
        except StopIteration:
            raise OracleArgError("uuids exhausted") from None

    saved = lt.uuid, lt.datetime, lt.time
    lt.uuid = types.SimpleNamespace(uuid4=_uuid4, UUID=uuid.UUID)
    lt.datetime = _DT
    lt.time = types.SimpleNamespace(monotonic=lambda: next(clock["mono"]))
    log = []
    pool = _Pool(log)
    schema = {"name": "public"}
    rec = lt.LLMTraceRecorder(
        pool_getter=lambda: pool,
        schema_getter=lambda: schema["name"],
        enabled=_arg(a, "enabled", bool),
        allowed_scopes=_arg(a, "scopes", list, []),
        max_chars=_arg(a, "max_chars", int),
        excluded_scopes=_arg(a, "exclude_scopes", list, []),
    )

    async def _no_timer():
        with rec._buffer_lock:
            rec._flush_scheduled = False

    rec._flush_later = _no_timer
    tracing.register_span_recorder(rec)
    contexts = {}
    try:
        for step in _arg(a, "steps", list):
            op = _arg(step, "op", str)
            schema["name"] = _arg(step, "schema", str, "public")
            if op == "flush":
                await rec.flush()
                continue
            if op == "attach":
                ctx = _trace(lt, _arg(step, "trace", dict, None), contexts)
                rec.attach_memory_ids(ctx, created=_arg(step, "created", list, None), source=_arg(step, "source", list, None))
                await rec._writes.drain("memory_ids")
                continue
            ended = _dt.datetime.fromisoformat(_arg(step, "ended_at", str))
            clock["now"] = ended
            duration = _float(_arg(step, "duration"))
            tokens = [
                lt._trace_ctx.set(_trace(lt, _arg(step, "trace", dict, None), contexts)),
                lt._call_metadata_ctx.set(_loads_opt(step, "call_metadata_json")),
                lt._request_ctx.set(_loads_opt(step, "request_json")),
                sc._current_bank_id.set(_arg(step, "current_bank_id", str, None)),
            ]
            try:
                err = _error(_arg(step, "error", dict, None))
                if op == "llm":
                    rec.record_llm_call(
                        provider=_arg(step, "provider", str),
                        model=_arg(step, "model", str),
                        scope=_arg(step, "scope", str),
                        messages=_arg(step, "messages", list),
                        response_content=_loads_opt(step, "response_json"),
                        input_tokens=_arg(step, "input_tokens", int),
                        output_tokens=_arg(step, "output_tokens", int),
                        duration=duration,
                        finish_reason=_arg(step, "finish_reason", str, None),
                        error=err,
                        tool_calls=[{"name": n} for n in _arg(step, "tool_calls", list, None) or []] or None,
                        cached_tokens=_arg(step, "cached_tokens", int),
                        thoughts_tokens=_arg(step, "thoughts_tokens", int),
                    )
                elif op == "model":
                    clock["mono"] = iter((0.0, duration))
                    added = _arg(step, "add_tokens", list, None) or []
                    output = _loads_opt(step, "response_json")

                    async def call():
                        for n in added:
                            lt.add_provider_input_tokens(n)
                        if err is not None:
                            raise err
                        return {"out": output}

                    owner = types.SimpleNamespace(provider_name=_arg(step, "provider", str), model=_arg(step, "model", str))
                    try:
                        await lt.trace_model_call(
                            owner,
                            _arg(step, "scope", str),
                            _arg(step, "input_count", int),
                            call,
                            request=_loads_opt(step, "request_input_json"),
                            output_of=(lambda r: r["out"]) if _arg(step, "has_output_of", bool, False) else None,
                        )
                    except Exception as e:
                        if e is not err:
                            raise
                else:
                    raise OracleArgError(f"unknown op {op!r}")
            finally:
                for var, tok in zip((lt._trace_ctx, lt._call_metadata_ctx, lt._request_ctx, sc._current_bank_id), tokens):
                    var.reset(tok)
            await asyncio.sleep(0)
            await asyncio.sleep(0)
        await rec.flush()
        await rec._writes.drain("memory_ids")
    finally:
        tracing.unregister_span_recorder(rec)
        lt.uuid, lt.datetime, lt.time = saved
    return {"log": log}


@fn("llmtrace.record")
def _record(a):
    """Run steps against a fresh LLMTraceRecorder; returns the statements its pool received.
    Steps: {"op":"llm"|"model", ...call fields, "ended_at", "duration"}, {"op":"flush"},
    {"op":"attach","trace","created","source"}; each may name its tenant "schema"."""
    return asyncio.run(_run(a))


@fn("llmtrace.safe_json")
def _safe_json(a):
    """_safe_json(json.loads(json_text), max_chars)."""
    return _hs("engine.llm_trace")._safe_json(json.loads(_arg(a, "json_text", str)), _arg(a, "max_chars", int))


@fn("llmtrace.scope_matches")
def _scope_matches(a):
    return _hs("engine.llm_trace")._scope_matches(_arg(a, "scope", str), frozenset(_arg(a, "patterns", list)))


def seeds():
    out = [
        ("llmtrace.safe_json", {"json_text": '{"a": [1, 2.5, "\\u00fc"], "b": null}', "max_chars": 50000}, "ok"),
        ("llmtrace.safe_json", {"json_text": '{"long": "' + "x" * 40 + '"}', "max_chars": 16}, "ok"),
        ("llmtrace.safe_json", {"json_text": "null", "max_chars": 10}, "ok"),
        ("llmtrace.safe_json", {"json_text": "[NaN, Infinity]", "max_chars": 0}, "ok"),
        ("llmtrace.scope_matches", {"scope": "embedding_query", "patterns": ["embedding_*"]}, "ok"),
        ("llmtrace.scope_matches", {"scope": "retain_extract_facts", "patterns": ["retain", "rerank"]}, "ok"),
    ]
    ended = "2026-03-01T10:00:00.123456+00:00"
    uuids = [str(uuid.UUID(int=(0x4000 << 64) | (0x8000 << 48) | n)) for n in range(8)]
    llm = {
        "op": "llm", "provider": "openai", "model": "m", "scope": "memory", "messages": [{"role": "user", "content": "hi"}],
        "response_json": '{"ok": true}', "input_tokens": 3, "output_tokens": 2, "cached_tokens": 0, "thoughts_tokens": 0,
        "duration": 0.25, "ended_at": ended, "finish_reason": "stop",
    }
    out.append(("llmtrace.record", {"enabled": True, "max_chars": 50000, "uuids": uuids, "steps": [llm]}, "ok"))
    out.append(("llmtrace.record", {"enabled": True, "max_chars": 50000, "uuids": uuids, "steps": [{"op": "bogus"}]}, "OracleArgError"))
    return out
