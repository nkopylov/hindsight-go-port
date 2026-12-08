"""Retain engine driver (plan P2.21b): executes the steps `hsrun drive` sends against a real MemoryEngine.

Run by hsrun only: .venv-ref/bin/python -s -P tools/pyoracle/drivers/retain.py, with the profile env
(database, proxy, LLM provider) and under the harness clock preload.

Protocol, one JSON object per line. After the engine initialized:
  -> {"ready": true, "impl": "python"}            (or {"ready": false, "error": "..."})
Then for each line on stdin, {"step": <name>, "op": <op>, "args": {...}, "tx": bool, "calls": [...]}:
  -> {"status": "ok", "result": <json>}
  -> {"status": "error", "error_class": "<type(e).__name__>", "error_msg": "<str(e)>"}
  -> {"status": "not_implemented", "error_msg": "..."}
EOF on stdin closes the engine. Steps file format and value tags: internal/retain/drivertest/steps.go.
"""

import asyncio
import base64
import dataclasses
import datetime as dt
import decimal
import enum
import importlib
import inspect
import json
import os
import sys
import traceback
import uuid

_ENGINE_PKG = "hindsight_api.engine"
_DRAIN_TIMEOUT = 60.0


class NotImplementedOp(Exception):
    pass


def decode(v):
    """Turns the tagged JSON values of a step's args into Python objects."""
    if isinstance(v, list):
        return [decode(x) for x in v]
    if not isinstance(v, dict):
        return v
    if len(v) == 1:
        (k, x), = v.items()
        if k == "$dt":
            t = dt.datetime.fromisoformat(x)
            return t
        if k == "$date":
            return dt.date.fromisoformat(x)
        if k == "$uuid":
            return uuid.UUID(x)
        if k == "$tuple":
            return tuple(decode(y) for y in x)
    if "$type" in v:
        cls = _resolve(v["$type"])
        return cls(**{k: decode(x) for k, x in v.get("fields", {}).items()})
    return {k: decode(x) for k, x in v.items()}


def encode(v):
    """Turns a result into plain JSON; asyncpg records become objects in column order."""
    if v is None or isinstance(v, (bool, int, str)):
        return v
    if isinstance(v, float):
        if v != v or v in (float("inf"), float("-inf")):
            return {"$float": repr(v)}
        return v
    if isinstance(v, enum.Enum):
        return encode(v.value)
    if isinstance(v, uuid.UUID):
        return str(v)
    if isinstance(v, (dt.datetime, dt.date, dt.time)):
        return v.isoformat()
    if isinstance(v, dt.timedelta):
        return {"$timedelta": v.total_seconds()}
    if isinstance(v, decimal.Decimal):
        return {"$decimal": str(v)}
    if isinstance(v, (bytes, bytearray, memoryview)):
        return {"$bytes": base64.b64encode(bytes(v)).decode("ascii")}
    if dataclasses.is_dataclass(v) and not isinstance(v, type):
        return {f.name: encode(getattr(v, f.name)) for f in dataclasses.fields(v)}
    if hasattr(v, "model_dump") and callable(v.model_dump):
        return encode(v.model_dump(mode="json"))
    if isinstance(v, tuple) and hasattr(v, "_asdict"):
        return {k: encode(x) for k, x in v._asdict().items()}
    if isinstance(v, dict):
        return {str(encode(k)) if not isinstance(k, str) else k: encode(x) for k, x in v.items()}
    if isinstance(v, (set, frozenset)):
        items = [encode(x) for x in v]
        return sorted(items, key=lambda x: json.dumps(x, sort_keys=True))
    if hasattr(v, "items") and hasattr(v, "keys"):
        return {k: encode(v[k]) for k in v.keys()}
    if isinstance(v, (list, tuple)) or hasattr(v, "tolist"):
        return [encode(x) for x in (v.tolist() if hasattr(v, "tolist") else v)]
    return {"$repr": f"{type(v).__name__}: {v!r}"}


def _resolve(path):
    """A dotted path: a module attribute under hindsight_api.engine (or an absolute hindsight_api path)."""
    if not path.startswith("hindsight_api."):
        path = _ENGINE_PKG + "." + path
    mod, _, attr = path.rpartition(".")
    try:
        m = importlib.import_module(mod)
    except ModuleNotFoundError as e:
        raise NotImplementedOp(f"no module {mod}: {e}") from None
    try:
        return getattr(m, attr)
    except AttributeError:
        raise NotImplementedOp(f"{mod} has no {attr}") from None


class Driver:
    def __init__(self):
        self.engine = None
        self.baseline = set()

    async def start(self):
        from hindsight_api.engine.memory_engine import MemoryEngine
        from hindsight_api.models import RequestContext

        self.rc = RequestContext(internal=True)
        self.engine = MemoryEngine(run_migrations=True)
        await self.engine.initialize()
        await self.drain()
        self.baseline = set(asyncio.all_tasks())

    async def close(self):
        if self.engine is not None:
            await self.engine.close()

    async def drain(self):
        """Waits for the tasks a step left running (fire-and-forget writes) and the LLM trace buffer."""
        me = asyncio.current_task()
        while True:
            pending = [t for t in asyncio.all_tasks() if t is not me and t not in self.baseline and not t.done()]
            if not pending:
                break
            await asyncio.wait(pending, timeout=_DRAIN_TIMEOUT)
            for t in pending:
                if not t.done():
                    print(f"drain: task {t.get_name()} ({t.get_coro()!r}) still running, treated as a daemon",
                          file=sys.stderr, flush=True)
                    self.baseline.add(t)
        rec = getattr(self.engine, "_llm_recorder", None)
        if rec is not None and hasattr(rec, "flush"):
            await rec.flush()

    async def run(self, req):
        op = req.get("op")
        if not isinstance(op, str) or not op:
            raise ValueError("step has no op")
        if op == "tx":
            return await self.tx(req.get("calls") or [])
        args = decode(req.get("args") or {})
        if not isinstance(args, dict):
            raise ValueError("args is not an object")
        named = getattr(self, "op_" + op, None) if "." not in op else None
        if named is not None:
            return await named(**args)
        if "." not in op:
            raise NotImplementedOp(f"unknown op {op}")
        if req.get("tx"):
            return (await self.tx([{"op": op, "args": req.get("args") or {}}]))[0]
        return await self.call(op, args, None)

    async def tx(self, calls):
        from hindsight_api.engine.db_utils import acquire_with_retry

        out = []
        async with acquire_with_retry(self.engine._backend) as conn:
            async with conn.transaction():
                for c in calls:
                    op = c.get("op", "")
                    if "." not in op:
                        raise ValueError(f"tx call {op!r}: only dotted function ops run inside tx")
                    out.append(await self.call(op, decode(c.get("args") or {}), conn))
        return out

    def _target(self, op):
        head, _, rest = op.partition(".")
        if head == "engine":
            f = getattr(self.engine, rest, None)
        elif head == "entity_resolver":
            f = getattr(self.engine.entity_resolver, rest, None)
        elif head == "ops":
            f = getattr(self.engine._backend.ops, rest, None)
        elif head == "store":
            from hindsight_api.engine.memories import get_memories

            f = getattr(get_memories(), rest, None)
        else:
            return _resolve(op)
        if f is None:
            raise NotImplementedOp(f"no {op}")
        return f

    async def _injected(self, name, args, conn):
        from hindsight_api.engine.schema import fq_store_table

        e = self.engine
        if name == "pool" or name == "backend":
            return e._backend
        if name == "ops":
            return e._backend.ops
        if name == "fq_table":
            return fq_store_table
        if name == "entity_resolver":
            return e.entity_resolver
        if name in ("embeddings_model", "embeddings"):
            return e.embeddings
        if name == "request_context":
            return self.rc
        if name == "config" and "bank_id" in args:
            return await self.bank_config(args["bank_id"])
        if name == "llm_config" and "bank_id" in args:
            return e._retain_llm_config.with_config(await self.bank_config(args["bank_id"]), bank_id=args["bank_id"], operation="retain")
        return inspect.Parameter.empty

    async def call(self, op, args, conn):
        """A function or bound method by dotted path; conn, pool, fq_table, ... are filled from the engine
        when the signature takes them and args does not."""
        from hindsight_api.engine.db_utils import acquire_with_retry

        f = self._target(op)
        params = inspect.signature(f).parameters
        kwargs = dict(args)
        needs_conn = "conn" in params and "conn" not in kwargs
        for name in params:
            if name in kwargs or name == "conn":
                continue
            v = await self._injected(name, args, conn)
            if v is not inspect.Parameter.empty:
                kwargs[name] = v
        if needs_conn and conn is None:
            async with acquire_with_retry(self.engine._backend) as c:
                kwargs["conn"] = c
                return await _maybe_await(f(**kwargs))
        if needs_conn:
            kwargs["conn"] = conn
        return await _maybe_await(f(**kwargs))

    async def bank_config(self, bank_id):
        return await self.engine._config_resolver.resolve_full_config(bank_id, self.rc)

    async def op_clock_now(self):
        return dt.datetime.now(dt.timezone.utc)

    async def op_ensure_bank(self, bank_id):
        await self.engine._authenticate_tenant(self.rc)
        return await self.engine._ensure_bank_exists(bank_id, self.rc)

    async def op_retain_batch(self, bank_id, contents, **kw):
        await self.engine._authenticate_tenant(self.rc)
        return await self.engine._retain_batch_async_internal(bank_id, contents, self.rc, **kw)

    async def op_retain_batch_async(self, bank_id, contents, outbox=False, **kw):
        """outbox: pass the retain.completed outbox factory the HTTP sync path and the worker build."""
        if outbox:
            kw["outbox_callback_factory"] = self.engine._build_retain_outbox_callback_factory(
                bank_id=bank_id, operation_id=kw.get("operation_id")
            )
        return await self.engine.retain_batch_async(bank_id, contents, request_context=self.rc, **kw)

    def _retain_mock(self):
        from hindsight_api.engine.providers.mock_llm import MockLLM

        impl = getattr(self.engine._retain_llm_config, "_provider_impl", None)
        if not isinstance(impl, MockLLM):
            raise NotImplementedOp("the retain LLM is not a MockLLM")
        return impl

    async def op_mock_llm_fail_on(self, marker, message):
        """From the first retain LLM call whose messages contain marker on, every call raises RuntimeError(message)."""
        mock = self._retain_mock()
        call = type(mock).call

        async def failing(*a, **kw):
            messages = kw.get("messages", a[0] if a else [])
            if any(marker in str(m.get("content", "")) for m in messages):
                mock.set_mock_exception(RuntimeError(message))
            return await call(mock, *a, **kw)

        mock.call = failing
        return None

    async def op_mock_llm_reset(self):
        mock = self._retain_mock()
        mock.__dict__.pop("call", None)
        mock._mock_exception = None
        return None

    async def op_extract_facts_from_contents(self, bank_id, contents, strategy=None):
        from hindsight_api.config_resolver import apply_strategy
        from hindsight_api.engine.retain.fact_extraction import extract_facts_from_contents
        from hindsight_api.engine.retain.types import RetainContent

        await self.engine._authenticate_tenant(self.rc)
        cfg = await self.bank_config(bank_id)
        effective = strategy or cfg.retain_default_strategy
        if effective:
            cfg = apply_strategy(cfg, effective)
        llm = self.engine._retain_llm_config.with_config(cfg, bank_id=bank_id, operation="retain")
        items = [c if isinstance(c, RetainContent) else RetainContent(**c) for c in contents]
        return await extract_facts_from_contents(items, llm, cfg, pool=self.engine._backend)


async def _maybe_await(v):
    if inspect.isawaitable(v):
        return await v
    return v


def _line(obj):
    try:
        s = json.dumps(obj, ensure_ascii=False, allow_nan=False, separators=(",", ":"))
    except (TypeError, ValueError) as e:
        s = json.dumps({"status": "error", "error_class": "DriverEncodeError", "error_msg": str(e)})
    return (s + "\n").encode("utf-8")


async def main():
    out = os.fdopen(os.dup(1), "wb")
    os.dup2(2, 1)
    sys.stdout = sys.stderr
    d = Driver()
    try:
        await d.start()
    except Exception as e:
        traceback.print_exc()
        out.write(_line({"ready": False, "error": f"{type(e).__name__}: {e}"}))
        out.flush()
        return 1
    out.write(_line({"ready": True, "impl": "python"}))
    out.flush()
    loop = asyncio.get_running_loop()
    try:
        while True:
            raw = await loop.run_in_executor(None, sys.stdin.buffer.readline)
            if not raw:
                break
            try:
                req = json.loads(raw.decode("utf-8"))
                print(f"-- step {req.get('step')}: {req.get('op')}", file=sys.stderr, flush=True)
                resp = {"status": "ok", "result": encode(await d.run(req))}
            except NotImplementedOp as e:
                resp = {"status": "not_implemented", "error_msg": str(e)}
            except Exception as e:
                traceback.print_exc()
                resp = {"status": "error", "error_class": type(e).__name__, "error_msg": str(e)}
            try:
                await d.drain()
            except Exception as e:
                traceback.print_exc()
                resp = {"status": "error", "error_class": type(e).__name__, "error_msg": f"after the step: {e}"}
            out.write(_line(resp))
            out.flush()
    finally:
        await d.close()
    return 0


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
