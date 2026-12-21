"""webhooks.deliver (plan P4.15): one run of MemoryEngine._handle_webhook_delivery with a fake HTTP
client, a fixed clock and the metadata UPDATE captured instead of executed.

args: task (the task dict, _retry_count and _operation_id included), signing (a webhook manager is
set), now (ISO time), reply: {"kind": "ok"|"upstream"|"error"|"blocked", "status", "body", "url",
"message"}.
"""

import asyncio
import contextlib
from datetime import datetime as _datetime
from unittest.mock import MagicMock

from oracle_fns import _arg, _hs, fn


@fn("webhooks.deliver")
def _deliver(a):
    me_mod = _hs("engine.memory_engine")
    guard = _hs("webhooks.url_guard")
    aio = _hs("engine.aiohttp_session")
    manager_mod = _hs("webhooks.manager")
    task = dict(_arg(a, "task", dict))
    reply = _arg(a, "reply", dict)
    now = _datetime.fromisoformat(_arg(a, "now", str))

    class FixedDatetime(_datetime):
        @classmethod
        def now(cls, tz=None):
            return now.astimezone(tz) if tz else now.replace(tzinfo=None)

    sent = []
    executed = []

    class FakeClient:
        async def request(self, method, url, *, headers, params, body, timeout_seconds):
            sent.append({"method": method, "url": url, "headers": [[k, v] for k, v in headers.items()],
                         "params": None if params is None else [[k, v] for k, v in params.items()],
                         "body": None if body is None else body.decode("utf-8", "surrogateescape"),
                         "timeout": timeout_seconds})
            kind = reply["kind"]
            if kind == "ok":
                return guard.WebhookResponse(status_code=reply["status"], body=reply["body"])
            if kind == "upstream":
                raise aio.UpstreamHTTPError(reply["status"], reply["body"], {}, reply["url"])
            if kind == "blocked":
                raise guard.WebhookURLError(reply["message"])
            raise RuntimeError(reply["message"])

    class FakeConn:
        async def execute(self, sql, *args):
            executed.append({"sql": sql, "args": [str(x) for x in args]})

    @contextlib.asynccontextmanager
    async def fake_acquire(backend):
        yield FakeConn()

    async def fake_backend():
        return None

    engine = me_mod.MemoryEngine.__new__(me_mod.MemoryEngine)
    engine._webhook_manager = manager_mod.WebhookManager(MagicMock(), []) if _arg(a, "signing", bool, True) else None
    engine._webhook_client = FakeClient()
    engine._get_backend = fake_backend
    saved = (me_mod.datetime, me_mod.acquire_with_retry)
    me_mod.datetime, me_mod.acquire_with_retry = FixedDatetime, fake_acquire
    try:
        try:
            asyncio.run(engine._handle_webhook_delivery(task))
            outcome = "ok"
        except me_mod.RetryTaskAt as e:
            outcome = f"RetryTaskAt: {e.retry_at.isoformat()} {e}"
        except Exception as e:
            outcome = f"{type(e).__name__}: {e}"
    finally:
        me_mod.datetime, me_mod.acquire_with_retry = saved
    return {"sent": sent, "executed": executed, "outcome": outcome}


def seeds():
    now = "2026-03-14T12:00:00+00:00"
    retried = {
        "type": "webhook_delivery",
        "url": "https://example.com/hook",
        "secret": "s",
        "event_type": "retain.completed",
        "payload": "{}",
        "event_id": "e",
        "http_config": {"headers": {"X-Custom": "kept"}},
        "_retry_count": 1,
        "_operation_id": "00000000-0000-4000-8000-000000000001",
    }
    bare = {"type": "webhook_delivery", "event_type": "retain.completed", "payload": "{}"}
    return [
        ("webhooks.deliver", {"task": retried, "signing": True, "now": now,
                              "reply": {"kind": "upstream", "status": 503, "body": "down", "url": "https://example.com/hook"}}, "ok"),
        ("webhooks.deliver", {"task": bare, "now": now, "reply": {"kind": "ok", "status": 200, "body": "ok"}}, "ok"),
    ]
