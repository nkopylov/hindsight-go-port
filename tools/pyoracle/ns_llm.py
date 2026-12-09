"""llm.* oracle functions for the internal/llm core (plan phase 2, P2.6).

llm.cross_loop_semaphore drives the real CrossLoopSemaphore deterministically: the waiter poll
delay is raised to an hour so a granted waiter never wakes on its own, and each grant is read
off the ticket the queue made for that acquire.
"""

import asyncio
import json
import random
import types

from oracle_fns import OracleArgError, _arg, _float, _hs, fn


def _opt_str(op, key):
    v = op.get(key)
    if v is not None and not isinstance(v, str):
        raise OracleArgError(f"op {key!r} must be a string or null")
    return v


async def _drive(capacity, ops):
    cl = _hs("_cross_loop")
    saved = cl._MIN_DELAY, cl._MAX_DELAY
    cl._MIN_DELAY = cl._MAX_DELAY = 3600.0
    tasks = {}
    try:
        sem = cl.CrossLoopSemaphore(capacity)
        tickets = {}
        current = [None]
        for q in (sem._waiters, sem._background_waiters):

            def make(tenant, bank, document, _orig=q.make_ticket):
                t = _orig(tenant, bank, document)
                tickets[current[0]] = t
                return t

            q.make_ticket = make
        seen = set()

        def granted():
            new = [i for i, t in tickets.items() if t.granted and i not in seen]
            seen.update(new)
            return new[0] if new else None

        out = []
        for op in ops:
            kind = op.get("op")
            if kind == "acquire":
                i = op.get("id")
                if not isinstance(i, int) or i in tasks:
                    raise OracleArgError("acquire needs a new integer id")
                current[0] = i
                tasks[i] = asyncio.ensure_future(
                    sem.acquire(
                        background=bool(op.get("background", False)),
                        tenant=_opt_str(op, "tenant"),
                        bank=_opt_str(op, "bank"),
                        document=_opt_str(op, "document"),
                    )
                )
                await asyncio.sleep(0)
                current[0] = None
                out.append({"queued": i in tickets})
            elif kind == "release":
                sem.release()
                out.append({"granted": granted()})
            elif kind == "cancel":
                task = tasks.get(op.get("id"))
                if task is None:
                    raise OracleArgError("cancel of an unknown id")
                task.cancel()
                await asyncio.gather(task, return_exceptions=True)
                out.append({"granted": granted()})
            else:
                raise OracleArgError(f"unknown op {kind!r}")
        return {"steps": out, "free": sem._free, "locked": sem.locked()}
    finally:
        for t in tasks.values():
            t.cancel()
        await asyncio.gather(*tasks.values(), return_exceptions=True)
        cl._MIN_DELAY, cl._MAX_DELAY = saved


@fn("llm.cross_loop_semaphore")
def _cross_loop_semaphore(a):
    """Run ops against CrossLoopSemaphore(capacity). Ops: {"op":"acquire","id","background",
    "tenant","bank","document"} -> {"queued"}; {"op":"release"} and {"op":"cancel","id"} ->
    {"granted": id or null}. Also returns the final free count and locked()."""
    capacity = _arg(a, "capacity", int)
    ops = _arg(a, "ops", list)
    return asyncio.run(_drive(capacity, ops))


@fn("llm.reask_messages")
def _reask_messages(a):
    """reask_messages(messages, reply, correction); reply is json.loads("reply_json_text"), or the
    plain string "reply_text", or None when neither is given."""
    messages = _arg(a, "messages", list)
    if "reply_json_text" in a:
        reply = json.loads(_arg(a, "reply_json_text", str))
    else:
        reply = _arg(a, "reply_text", str, None)
    return _hs("engine.llm_wrapper").reask_messages(messages, reply, _arg(a, "correction", str))


@fn("llm.scope_operation")
def _scope_operation(a):
    """The per-op semaphore bucket _semaphores_for_scope picks for a scope under a trace operation."""
    w = _hs("engine.llm_wrapper")
    operation = _arg(a, "operation", str, None)
    op = w._scope_to_operation(_arg(a, "scope", str))
    if operation and operation.startswith(w._MENTAL_MODEL_REFRESH_SCOPES):
        op = "mental_model_refresh"
    return op


@fn("llm.jittered_backoff")
def _jittered_backoff(a):
    """jittered_backoff(attempt, initial, max) with random.random() pinned to "u"."""
    rr = _hs("engine.remote_retry")
    u = _float(_arg(a, "u"))

    class _Pinned(random.Random):
        def random(self):
            return u

    saved = rr.random
    rr.random = types.SimpleNamespace(uniform=_Pinned().uniform)
    try:
        return rr.jittered_backoff(_arg(a, "attempt", int), _float(_arg(a, "initial")), _float(_arg(a, "max")))
    finally:
        rr.random = saved


def _arrivals(rows):
    ops = [{"op": "acquire", "id": 0}]
    for i, (tenant, bank, document) in enumerate(rows, 1):
        ops.append({"op": "acquire", "id": i, "tenant": tenant, "bank": bank, "document": document})
    ops += [{"op": "release"}] * (len(rows) + 1)
    return ops


def seeds():
    out = []

    def add(name, args, expect="ok"):
        out.append((name, args, expect))

    add("llm.cross_loop_semaphore", {"capacity": 1, "ops": _arrivals([("t1", "a", "doc")] * 4 + [("t1", "b", "doc")])})
    add("llm.cross_loop_semaphore", {"capacity": 1, "ops": _arrivals([("t1", f"bank{i}", None) for i in range(4)] + [("t2", "only", None)] * 2)})
    add("llm.cross_loop_semaphore", {"capacity": 1, "ops": _arrivals([("t1", "a", "big")] * 4 + [("t1", "a", f"s{i}") for i in range(6)])})
    add("llm.cross_loop_semaphore", {"capacity": 2, "ops": [
        {"op": "acquire", "id": 0}, {"op": "acquire", "id": 1}, {"op": "acquire", "id": 2, "background": True},
        {"op": "acquire", "id": 3}, {"op": "cancel", "id": 3}, {"op": "release"}, {"op": "acquire", "id": 4},
        {"op": "release"}, {"op": "cancel", "id": 4}, {"op": "release"}]})
    add("llm.cross_loop_semaphore", {"capacity": 1, "ops": [{"op": "acquire", "id": 0}, {"op": "bogus"}]}, "OracleArgError")
    msgs = [{"role": "system", "content": "sys"}, {"role": "user", "content": "Привет"}]
    add("llm.reask_messages", {"messages": msgs, "reply_json_text": '{"facts": [{"what": "ü", "n": 1.0}], "x": null}', "correction": "fix"})
    add("llm.reask_messages", {"messages": msgs, "reply_json_text": "[1, 2.5, true, \"a\\u0000\"]", "correction": ""})
    add("llm.reask_messages", {"messages": [], "reply_text": "raw reply", "correction": "c"})
    add("llm.reask_messages", {"messages": [], "correction": "none"})
    for scope in ("retain_extract_facts", "reflect", "consolidation", "refresh_mental_model", "memory", "verification"):
        add("llm.scope_operation", {"scope": scope})
    add("llm.scope_operation", {"scope": "reflect_tool_call", "operation": "refresh_mental_model"})
    for attempt, u in ((0, 0.0), (3, 0.5), (10, 0.999), (60, 0.25)):
        add("llm.jittered_backoff", {"attempt": attempt, "initial": 1.0, "max": 60.0, "u": u})
    return out
