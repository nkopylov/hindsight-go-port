"""worker.* oracle functions: task outcome classification (plan phase 4, P4.4; gate G4.2).

An error is given as a spec object that both sides build into their own exception:

    {"cls": <class>, "msg": str, "status": int, "code": <sqlstate>, "detail": str, "hint": str,
     "at": <iso datetime>, "retryable": bool, "cause": <spec>, "context": <spec>}

``cls`` "pg" is an asyncpg error built from its SQLSTATE ``code``; "go-wrap" is a Go-only
transparent wrapper (``fmt.Errorf("%w")``) that Python does not have, so it builds its ``cause``.
``cause`` and ``context`` set ``__cause__`` and ``__context__``.
"""

import asyncio
import datetime as dt
import logging
import types

from oracle_fns import OracleArgError, _arg, _hs, fn

NOW = dt.datetime(2026, 3, 14, 12, 0, 0, tzinfo=dt.UTC)

_OPENAI_STATUS = {
    "BadRequestError", "AuthenticationError", "PermissionDeniedError", "NotFoundError", "ConflictError",
    "UnprocessableEntityError", "RateLimitError", "InternalServerError", "APIStatusError",
}
_BUILTIN = {"Exception", "ValueError", "RuntimeError", "TimeoutError", "NotImplementedError", "KeyError", "TypeError"}


def _iso(s):
    return dt.datetime.fromisoformat(s)


def _request():
    import httpx2

    return httpx2.Request("POST", "http://127.0.0.1:9/v1/chat/completions")


def _hindsight_class(name):
    where = {
        "BankDeletedError": "engine.bank_life",
        "EmbeddingsUnavailableError": "engine.retain.embedding_utils",
        "InvalidRetainRequestError": "engine.memory_engine",
        "ProviderContentPolicyError": "engine.llm_interface",
        "ProviderAuthError": "engine.llm_interface",
        "ProviderUnavailableError": "engine.llm_interface",
        "ConcurrentAppendConflict": "engine.retain.types",
        "StoreWriteConflict": "engine.memories.base",
        "StoreWriteUnavailable": "engine.memories.base",
        "OutputTooLongError": "engine.llm_interface",
        "ChunkIdOwnedByAnotherBank": "engine.memories.base",
    }
    if name not in where:
        return None
    return getattr(_hs(where[name]), name)


def build_error(spec):
    if not isinstance(spec, dict):
        raise OracleArgError("error spec must be an object")
    cls = _arg(spec, "cls", str)
    msg = _arg(spec, "msg", str, "")
    if cls == "go-wrap":
        return build_error(_arg(spec, "cause", dict))
    if cls == "openai-raw":
        import httpx2
        import openai

        client = openai.OpenAI(api_key="k", base_url="http://127.0.0.1:9/v1")
        resp = httpx2.Response(_arg(spec, "status", int), text=_arg(spec, "body", str), request=_request())
        return client._make_status_error_from_response(resp)
    if cls == "pydantic":
        import json

        import pydantic

        class Fact(pydantic.BaseModel):
            text: str
            count: int

        try:
            Fact.model_validate(json.loads(msg))
        except pydantic.ValidationError as ve:
            return ve
        raise OracleArgError("pydantic spec validated")
    if cls == "pg":
        from asyncpg.exceptions import PostgresError

        fields = {"C": _arg(spec, "code", str), "M": msg}
        if spec.get("detail") is not None:
            fields["D"] = spec["detail"]
        if spec.get("hint") is not None:
            fields["H"] = spec["hint"]
        e = PostgresError.new(fields)
    elif cls in _OPENAI_STATUS:
        import httpx2
        import openai

        resp = httpx2.Response(_arg(spec, "status", int), request=_request())
        e = getattr(openai, cls)(msg, response=resp, body=None)
    elif cls in ("APIConnectionError", "APITimeoutError"):
        import openai

        e = getattr(openai, cls)(request=_request())
    elif cls == "ProviderRateLimitResetError":
        e = _hs("engine.llm_interface").ProviderRateLimitResetError(_iso(_arg(spec, "at", str)), msg)
    elif cls == "RetryTaskAt":
        e = _hs("worker.exceptions").RetryTaskAt(_iso(_arg(spec, "at", str)), msg)
    elif cls == "DeferOperation":
        e = _hs("worker.exceptions").DeferOperation(_iso(_arg(spec, "at", str)), msg)
    elif cls == "MentalModelRefreshError":
        e = _hs("engine.memory_engine").MentalModelRefreshError(
            msg, outcome="refresh_failed_error", reason="unexpected_error", retryable=_arg(spec, "retryable", bool, True)
        )
    elif cls in _BUILTIN:
        e = __builtins__[cls](msg) if isinstance(__builtins__, dict) else getattr(__builtins__, cls)(msg)
    else:
        c = _hindsight_class(cls)
        if c is None:
            raise OracleArgError(f"unknown error class {cls!r}")
        e = c(msg)
    if spec.get("cause") is not None:
        e.__cause__ = build_error(spec["cause"])
    if spec.get("context") is not None:
        e.__context__ = build_error(spec["context"])
    return e


@fn("worker.format_task_error")
def _format(a):
    return _hs("worker.exceptions").format_task_error(build_error(_arg(a, "error", dict)))


@fn("worker.is_store_backpressure")
def _backpressure(a):
    return _hs("worker.backpressure").is_store_backpressure(build_error(_arg(a, "error", dict)))


@fn("worker.is_append_conflict")
def _append_conflict(a):
    return _hs("worker.backpressure").is_append_conflict(build_error(_arg(a, "error", dict)))


@fn("worker.is_non_retryable")
def _non_retryable(a):
    return _hs("engine.memory_engine")._is_non_retryable_task_error(build_error(_arg(a, "error", dict)))


@fn("worker.consolidation_backoff")
def _backoff(a):
    return _hs("engine.memory_engine")._consolidation_retry_backoff_seconds(_arg(a, "retry_count", int))


@fn("worker.append_conflict_defer_seconds")
def _defer_seconds(a):
    """_append_conflict_defer_seconds with random.uniform answering ``uniform``; float as bits."""
    import struct

    poller = _hs("worker.poller")
    u = _arg(a, "uniform", (int, float))
    orig = poller.random
    poller.random = types.SimpleNamespace(uniform=lambda lo, hi: u)
    try:
        if a.get("base") is None:
            v = poller._append_conflict_defer_seconds(_arg(a, "defer_count", int))
        else:
            v = poller._append_conflict_defer_seconds(_arg(a, "defer_count", int), float(a["base"]))
    finally:
        poller.random = orig
    return {"f64": struct.pack(">d", v).hex()}


class _Frozen(dt.datetime):
    @classmethod
    def now(cls, tz=None):
        return NOW if tz is not None else NOW.replace(tzinfo=None)


_HANDLERS = {
    "batch_retain": "_handle_batch_retain",
    "file_convert_retain": "_handle_file_convert_retain",
    "import_documents": "_handle_import_documents",
    "export_documents": "_handle_export_documents",
    "export_bank": "_handle_export_bank",
    "import_bank": "_handle_import_bank",
    "clone_bank": "_handle_clone_bank",
    "consolidation": "_handle_consolidation",
    "graph_maintenance": "_handle_graph_maintenance",
    "vector_index_maintenance": "_handle_vector_index_maintenance",
    "refresh_mental_model": "_handle_refresh_mental_model",
    "webhook_delivery": "_handle_webhook_delivery",
}


def _outcome_of(e):
    ex = _hs("worker.exceptions")
    if e is None:
        return {"kind": "return"}
    if isinstance(e, ex.RetryTaskAt):
        return {"kind": "retry", "at": e.retry_at.isoformat(), "message": str(e)}
    if isinstance(e, ex.DeferOperation):
        return {"kind": "defer", "at": e.exec_date.isoformat(), "reason": e.reason}
    return {"kind": "raise", "error": ex.format_task_error(e)}


async def _engine_outcome(a, err, calls):
    me = _hs("engine.memory_engine")
    eng = me.MemoryEngine.__new__(me.MemoryEngine)
    eng._audit_logger = None
    task_type = _arg(a, "task_type", str)
    op = "00000000-0000-4000-8000-000000000001" if _arg(a, "has_operation", bool) else None
    other = _arg(a, "other_pending", str, None)

    async def raiser(*_a, **_k):
        if err is not None:
            raise err

    for name in _HANDLERS.values():
        setattr(eng, name, raiser)
    eng._mental_model_refreshed_event = lambda *x, **k: None
    ks = _hs("knowledge.service")
    orig_ingest = ks.run_ingest_task
    ks.run_ingest_task = raiser

    async def mark_failed(operation_id, msg, tb):
        calls.append(["mark_failed", msg])

    async def mark_completed(operation_id, *x, **k):
        calls.append(["mark_completed"])

    async def completed_webhook(**k):
        calls.append(["mark_completed"])

    async def cons_webhook(**k):
        calls.append(["webhook", "consolidation.completed", k["status"], k.get("error_message")])

    async def refresh_webhook(task_dict, e, msg, schema):
        calls.append(["webhook", "mental_model.refreshed", "failed", msg])

    async def pause(bank_id, mental_model_id):
        calls.append(["pause_automatic_refresh"])

    async def find_other(**k):
        calls.append(["find_other_pending"])
        return other

    async def superseded(operation_id, by, msg):
        calls.append(["mark_superseded", by, msg])

    async def delete(operation_id):
        calls.append(["delete_operation"])

    eng._mark_operation_failed = mark_failed
    eng._mark_operation_completed = mark_completed
    eng._mark_operation_completed_and_fire_webhook = completed_webhook
    eng._fire_consolidation_webhook = cons_webhook
    eng._fire_mental_model_refresh_failed_webhook = refresh_webhook
    eng._pause_automatic_refresh = pause
    eng._find_other_pending_consolidation = find_other
    eng._mark_operation_superseded = superseded
    eng._delete_operation_record = delete

    cfg = types.SimpleNamespace(
        worker_max_retries=_arg(a, "max_retries", int, 3),
        worker_task_retry_backoff_seconds=_arg(a, "retry_backoff", int, 60),
    )
    orig = me.datetime, me.get_config
    me.datetime, me.get_config = _Frozen, lambda: cfg
    task = {"type": task_type, "bank_id": "bank-a", "_retry_count": _arg(a, "retry_count", int)}
    if op:
        task["operation_id"] = op
    try:
        await eng._dispatch_task(task, task_type, op, None)
    except Exception as e:  # noqa: BLE001 - the raise is the answer
        return e
    finally:
        me.datetime, me.get_config = orig
        ks.run_ingest_task = orig_ingest
    return None


async def _poller_outcome(a, raised, calls):
    poller = _hs("worker.poller")
    p = poller.WorkerPoller.__new__(poller.WorkerPoller)
    task_type = _arg(a, "task_type", str)
    task = poller.ClaimedTask(operation_id="00000000-0000-4000-8000-000000000001",
                              task_dict={"type": task_type, "bank_id": "bank-a"}, schema=None)
    counts = _arg(a, "defer_counts", dict, {})

    async def run_executor(*_a, **_k):
        if raised is not None:
            raise raised

    async def write_terminal(t, status, write):
        await write()
        return True

    async def defer_count(t, key=poller._APPEND_CONFLICT_DEFER_COUNT_KEY):
        calls.append(["defer_count", key])
        return counts.get(key, 0)

    async def defer_all(t, at, reason, metadata=None):
        calls.append(["defer", at.isoformat(), reason, metadata])

    async def retry_all(t, at, msg):
        calls.append(["retry", at.isoformat(), msg])

    async def failed_all(t, msg):
        calls.append(["failed", msg])

    async def completed_all(t):
        calls.append(["completed"])

    async def notify(t, message, stage):
        calls.append(["notify", message, stage])

    p._run_executor = run_executor
    p._write_terminal = write_terminal
    p._defer_count = defer_count
    p._defer_all = defer_all
    p._schedule_retry_all = retry_all
    p._mark_all_failed = failed_all
    p._mark_all_completed = completed_all
    p._notify_wall_timeout = notify
    u = _arg(a, "uniform", (int, float), 1.0)
    cfg = types.SimpleNamespace(backpressure_defer_seconds=_arg(a, "backpressure_defer_seconds", int, 120))
    orig = poller.datetime, poller.random, poller.get_config
    poller.datetime = _Frozen
    poller.random = types.SimpleNamespace(uniform=lambda lo, hi: u)
    poller.get_config = lambda: cfg
    try:
        await p._execute_task_inner(task)
    finally:
        poller.datetime, poller.random, poller.get_config = orig


@fn("worker.dispatch")
def _dispatch(a):
    """MemoryEngine._dispatch_task with a handler raising ``error``, then the poller's
    _execute_task_inner on what escaped it. Every side effect is a call in order."""
    err = build_error(_arg(a, "error", dict)) if a.get("error") is not None else None
    engine_calls, poller_calls = [], []

    async def run():
        raised = await _engine_outcome(a, err, engine_calls)
        out = _outcome_of(raised)
        await _poller_outcome(a, raised, poller_calls)
        return out

    logging.disable(logging.CRITICAL)
    try:
        out = asyncio.run(run())
    finally:
        logging.disable(logging.NOTSET)
    return {"engine": out, "engine_calls": engine_calls, "poller_calls": poller_calls}


@fn("worker.timedelta_us")
def _timedelta_us(a):
    """timedelta(seconds=x) in whole microseconds; x as a float or {"f64": hex}."""
    from oracle_fns import _float

    return dt.timedelta(seconds=_float(_arg(a, "seconds"))) // dt.timedelta(microseconds=1)


def seeds():
    out = []
    for spec in (
        {"cls": "ValueError", "msg": "bad"},
        {"cls": "pg", "code": "23505", "msg": "duplicate key", "detail": "Key (id)=(1) already exists."},
        {"cls": "RateLimitError", "status": 429, "msg": "Error code: 429 - slow down"},
        {"cls": "RuntimeError", "msg": "x", "cause": {"cls": "Exception", "msg": "fold behind by 3"}},
    ):
        out.append(("worker.format_task_error", {"error": spec}, "ok"))
        out.append(("worker.is_store_backpressure", {"error": spec}, "ok"))
        out.append(("worker.is_non_retryable", {"error": spec}, "ok"))
        out.append(("worker.is_append_conflict", {"error": spec}, "ok"))
    out.append(("worker.is_append_conflict", {"error": {"cls": "RuntimeError", "msg": "x", "cause": {"cls": "ConcurrentAppendConflict", "msg": "moved"}}}, "ok"))
    out.append(("worker.timedelta_us", {"seconds": 1.5}, "ok"))
    out.append(("worker.timedelta_us", {"seconds": {"f64": "3fb999999999999a"}}, "ok"))
    out.append(("worker.consolidation_backoff", {"retry_count": 9}, "ok"))
    out.append(("worker.append_conflict_defer_seconds", {"defer_count": 3, "uniform": 0.75}, "ok"))
    out.append(("worker.dispatch", {"task_type": "consolidation", "error": {"cls": "RuntimeError", "msg": "boom"},
                                    "retry_count": 2, "has_operation": True}, "ok"))
    return out
