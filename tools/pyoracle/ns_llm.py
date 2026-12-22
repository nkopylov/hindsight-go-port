"""llm.* oracle functions for the internal/llm core (plan phase 2, P2.6).

llm.cross_loop_semaphore drives the real CrossLoopSemaphore deterministically: the waiter poll
delay is raised to an hour so a granted waiter never wakes on its own, and each grant is read
off the ticket the queue made for that acquire.
"""

import asyncio
import datetime as dt
import json
import logging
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


class _ChainMember:
    """An LLMProvider stand-in whose next reply or failure is named by ``outcome``."""

    def __init__(self, idx, calls):
        self.idx, self.calls, self.outcome = idx, calls, "ok"
        self.provider, self.model = f"p{idx}", f"m{idx}"

    def _reply(self):
        self.calls.append(self.idx)
        kind, _, hours = self.outcome.partition(":")
        if kind == "fail":
            raise RuntimeError(f"member {self.idx} is down")
        if kind == "toolong":
            raise _hs("engine.llm_wrapper").OutputTooLongError("too long")
        if kind == "reset":
            at = dt.datetime(2026, 1, 1, tzinfo=dt.UTC) + dt.timedelta(hours=int(hours))
            raise _hs("engine.llm_interface").ProviderRateLimitResetError(at, f"member {self.idx} resets in {hours}h")
        return kind

    async def call(self, **kwargs):
        return types.SimpleNamespace(content=f"{self._reply()} {self.idx}")

    async def call_with_tools(self, **kwargs):
        rm = _hs("engine.response_models")
        kind = self._reply()
        content = {"empty": None, "blank": " \n"}.get(kind, f"{kind} {self.idx}")
        calls = [rm.LLMToolCall(id="c", name="recall", arguments={})] if kind == "call" else []
        return rm.LLMToolCallResult(content=content, tool_calls=calls, finish_reason="stop")


def _chain(a, calls):
    strategy = _hs("config").LLMStrategyConfig.model_validate(_arg(a, "strategy", dict))
    members = [_ChainMember(i, calls) for i in range(_arg(a, "members", int))]
    return _hs("engine.multi_llm").MultiLLMProvider(members, strategy)


@fn("llm.multi_llm")
def _multi_llm(a):
    """Drive MultiLLMProvider: each step {"at": monotonic seconds, "tools": bool, "check": bool,
    "outcomes": [per member]} makes one call, whose accept_reply refuses "bad" replies when check
    is set. Returns {"calls", "reply" or "error", "logs"} per step."""
    m = _hs("engine.multi_llm")
    calls = []
    chain = _chain(a, calls)
    logs = []
    handler = logging.Handler()
    handler.emit = lambda r: logs.append(r.getMessage())
    saved = m.time, m.logger.level
    clock = [0.0]
    m.time = types.SimpleNamespace(monotonic=lambda: clock[0])
    m.logger.addHandler(handler)
    m.logger.setLevel(logging.INFO)
    out = []
    try:
        for step in _arg(a, "steps", list):
            clock[0] = float(step["at"])
            for member, outcome in zip(chain.members, step["outcomes"], strict=True):
                member.outcome = outcome
            calls.clear()
            logs.clear()
            accept = (lambda r: not (r.content or "").startswith("bad")) if step["check"] else None
            row = {}
            try:
                if step["tools"]:
                    r = asyncio.run(chain.call_with_tools(messages=[], tools=[], accept_reply=accept))
                else:
                    r = asyncio.run(chain.call(messages=[], accept_reply=accept))
                row["reply"] = r.content
            except Exception as e:
                row["error"] = f"{type(e).__name__}: {e}"
            out.append({**row, "calls": list(calls), "logs": list(logs)})
        return out
    finally:
        m.logger.removeHandler(handler)
        m.time = saved[0]
        m.logger.setLevel(saved[1])


@fn("llm.multi_llm_route")
def _multi_llm_route(a):
    """The member index member_for_metadata selects for json.loads("metadata"), or null."""
    member = _chain(a, []).member_for_metadata(json.loads(_arg(a, "metadata", str)))
    return None if member is None else member.idx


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
    step = {"at": 1.0, "tools": False, "check": True, "outcomes": ["fail", "ok"]}
    add("llm.multi_llm", {"members": 2, "strategy": {"mode": "failover"}, "steps": [step, {**step, "tools": True, "at": 70.0}]})
    add("llm.multi_llm", {"members": 2, "strategy": {"mode": "round-robin", "weights": [1]}, "steps": []}, "ValueError")
    routes = {"mode": "metadata", "routes": [{"key": "k", "value": "true", "member": 1}]}
    add("llm.multi_llm_route", {"members": 2, "strategy": routes, "metadata": '{"k": [1, true]}'})
    return out
