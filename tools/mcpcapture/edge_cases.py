"""MCP edge-case wire corpus on the production freeze (hindsight-api-slim 1.3.3, fastmcp 4.2.6, mcp 2.3.0).

Run with the reference interpreter from the repository root:

    .venv-ref/bin/python -I tools/mcpcapture/edge_cases.py           # (re)write testdata/mcp/kb-off/edge-cases
    .venv-ref/bin/python -I tools/mcpcapture/edge_cases.py --check   # regenerate in a temp dir, compare bytes

The real ``MCPMiddleware`` and the three FastMCP apps run in process (ASGI, lifespans started) over a stub
engine, with ``HINDSIGHT_API_ENABLE_KB=false``, ``PYTHONHASHSEED=0`` and ``TZ=UTC``. Two corpora:

* ``02-replay.sse.txt``: research note 02's ``call.py`` corpus, same mock engine and calls, so it diffs against
  ``docs/research/02-mcp-goldens/calls-edge-cases.sse.txt`` (fastmcp 3.4.11 / mcp 1.30.0).
* ``<nn>-<name>.wire``: the prod-freeze edge cases (see the README written next to them).

The diff against 02 goes to ``prodfreeze-diff.md`` in the output directory and to
``runs/p5/mcp-prodfreeze-diff.md``.
"""

from __future__ import annotations

import argparse
import asyncio
import enum
import filecmp
import json
import os
import re
import shutil
import sys
import tempfile
import uuid
from contextlib import AsyncExitStack, asynccontextmanager, nullcontext
from datetime import UTC, date, datetime
from pathlib import Path
from types import SimpleNamespace
from typing import Any

REPO = Path(__file__).resolve().parents[2]
OUT = REPO / "testdata" / "mcp" / "kb-off" / "edge-cases"
RUNS_DIFF = REPO / "runs" / "p5" / "mcp-prodfreeze-diff.md"
GOLD02 = REPO / "docs" / "research" / "02-mcp-goldens" / "calls-edge-cases.sse.txt"
VS02_TOOLS = REPO / "testdata" / "mcp" / "vs-02-goldens.txt"

CHILD_ENV = {
    "PYTHONHASHSEED": "0",
    "TZ": "UTC",
    "HINDSIGHT_API_ENABLE_KB": "false",
    "HINDSIGHT_API_LOG_LEVEL": "error",
}
PIN = {
    "hindsight-api-slim": "1.3.3",
    "fastmcp": "4.2.6",
    "mcp": "2.3.0",
    "pydantic": "2.14.4",
}
SID_RE = re.compile(rb"\b[0-9a-f]{32}\b")
ACCEPT_BOTH = "application/json, text/event-stream"
CLIENT_INFO = {"name": "edge", "version": "0"}


def reexec() -> None:
    if os.environ.get("HS_MCPCAPTURE_CHILD") == "1":
        return
    env = {
        "PATH": "/usr/bin:/bin",
        "HOME": os.environ.get("HOME", "/"),
        **CHILD_ENV,
        "HS_MCPCAPTURE_CHILD": "1",
    }
    os.execve(
        sys.executable,
        [sys.executable, "-s", "-P", str(Path(__file__).resolve()), *sys.argv[1:]],
        env,
    )


def check_versions() -> None:
    from importlib.metadata import version

    got = {name: version(name) for name in PIN}
    if got != PIN:
        raise SystemExit(f"not the production freeze: {got} != {PIN}")


def engine_02():
    from unittest.mock import MagicMock

    unit = {
        "id": uuid.UUID("11111111-2222-3333-4444-555555555555"),
        "text": 'Привет — <b> & "q"',
        "occurred_start": datetime(2024, 1, 15, 10, 30, tzinfo=UTC),
        "score": 0.1 + 0.2,
        "big": 1e20,
        "tags": [],
        "none": None,
    }
    m = MagicMock()
    m._operation_validator = None

    async def _cfg(bank_id, ctx):
        return (
            {"mcp_server_instructions": "Bank instr for " + bank_id}
            if bank_id == "withinstr"
            else {}
        )

    m._config_resolver.get_bank_config = _cfg

    async def _alias(bank_id, request_context=None):
        return bank_id

    m.resolve_bank_alias = _alias

    async def _refuse(bank_id, request_context=None):
        return None

    m.refuse_knowledge_bank = _refuse

    async def _auth(ctx):
        return None

    m._tenant_extension.authenticate_mcp = _auth

    async def _get_unit(bank, mid, request_context=None):
        if mid == "missing":
            return None
        if mid == "boom":
            raise RuntimeError('relation "memory_units" does not exist')
        return dict(unit)

    m.get_memory_unit = _get_unit

    async def _list_tags(bank, pattern=None, limit=100, offset=0, request_context=None):
        return {
            "items": [{"tag": "a", "count": 1}],
            "total": 1,
            "limit": limit,
            "offset": offset,
        }

    m.list_tags = _list_tags
    m.audit_logger.action_allowed = lambda name: False
    return m


def norm(v: Any) -> Any:
    from pydantic import BaseModel

    if isinstance(v, enum.Enum):
        return f"<{type(v).__name__}.{v.name}>"
    if v is None or isinstance(v, (bool, int, float, str)):
        return v
    if isinstance(v, datetime):
        return f"<datetime {v.isoformat()}>"
    if isinstance(v, date):
        return f"<date {v.isoformat()}>"
    if isinstance(v, uuid.UUID):
        return f"<UUID {v}>"
    if isinstance(v, (list, tuple)):
        return [norm(x) for x in v]
    if isinstance(v, (set, frozenset)):
        return {"<" + type(v).__name__ + ">": sorted(norm(x) for x in v)}
    if isinstance(v, dict):
        return {str(k): norm(x) for k, x in v.items()}
    if isinstance(v, BaseModel):
        return {"<" + type(v).__name__ + ">": v.model_dump(mode="json")}
    if type(v).__name__ == "_KeepParent" or "KEEP_PARENT" in repr(v):
        return "<KEEP_PARENT>"
    return f"<{type(v).__name__} {v!r}>"


def leaves(v: Any):
    if isinstance(v, dict):
        for x in v.values():
            yield from leaves(x)
    elif isinstance(v, (list, tuple)):
        for x in v:
            yield from leaves(x)
    else:
        yield v


class AuditStub:
    def __init__(self, enabled: bool) -> None:
        self.enabled = enabled
        self.entries: list[Any] = []

    def action_allowed(self, name: str) -> bool:
        return self.enabled

    async def should_log(self, name: str, bank_id: str | None) -> bool:
        return True

    def destructive_op(self, *args: Any, **kwargs: Any):
        return nullcontext()

    def log_fire_and_forget(self, entry: Any) -> None:
        self.entries.append(entry)


BANK_CONFIG: dict[str, Any] = {
    "withinstr": {"mcp_server_instructions": "  Bank instr — для withinstr\n "},
    "blankinstr": {"mcp_server_instructions": "   \n"},
    "intinstr": {"mcp_server_instructions": 123},
    "gated": {"mcp_enabled_tools": ["recall", "get_knowledge_base_tree", "list_banks"]},
    "nonetools": {"mcp_enabled_tools": []},
}


class EchoEngine:
    """Engine stub: each call answers with what the tool handed it, so coercion and defaults show on the wire."""

    def __init__(self, tenant_auth=None, audit: bool = False) -> None:
        self._operation_validator = None
        self._config_resolver = SimpleNamespace(
            get_bank_config=self._bank_config,
            resolve_full_config=self._full_config,
        )
        self._tenant_extension = SimpleNamespace(
            authenticate_mcp=tenant_auth or self._no_auth
        )
        self.audit_logger = AuditStub(audit)

    @staticmethod
    async def _no_auth(ctx):
        return None

    @staticmethod
    async def _bank_config(bank_id, ctx):
        if bank_id == "failinstr":
            raise RuntimeError("bank config lookup failed")
        return dict(BANK_CONFIG.get(bank_id, {}))

    @staticmethod
    async def _full_config(bank_id, ctx):
        return SimpleNamespace(default_timezone=None)

    async def resolve_bank_alias(self, bank_id, request_context=None):
        return {"alias-b": "real-b"}.get(bank_id, bank_id)

    async def refuse_knowledge_bank(self, bank_id, request_context=None):
        return None

    def __getattr__(self, name: str):
        if name.startswith("_"):
            raise AttributeError(name)

        async def call(*args: Any, **kwargs: Any) -> Any:
            from hindsight_api.models import RequestContext

            args = tuple(a for a in args if not isinstance(a, RequestContext))
            kwargs = {
                k: v for k, v in kwargs.items() if not isinstance(v, RequestContext)
            }
            flat = list(leaves([*args, *kwargs.values()]))
            if "boom" in flat:
                raise RuntimeError('relation "memory_units" does not exist')
            if "value-error" in flat:
                raise ValueError("engine rejected the value")
            if "missing" in flat:
                return False if name.startswith("delete_") else None
            echo = {"engine": name, "args": norm(list(args)), "kwargs": norm(kwargs)}
            return self._shape(name, echo)

        return call

    @staticmethod
    def _shape(name: str, echo: dict) -> Any:
        from hindsight_api.engine.response_models import (
            MemoryFact,
            RecallResult,
            ReflectResult,
        )

        text = json.dumps(echo, ensure_ascii=False)
        if name == "recall_async":
            return RecallResult(
                results=[MemoryFact(id="echo", text=text, fact_type="world")]
            )
        if name == "reflect_async":
            return ReflectResult(text=text, based_on={})
        if name == "submit_async_retain":
            return {"operation_id": echo}
        if name == "retain_batch_async":
            return [[text]]
        if name == "list_page_nodes":
            return []
        if name == "search_pages":
            return [echo]
        return echo


@asynccontextmanager
async def served(
    memory, env: dict[str, str] | None = None, auth_token: str | None = None
):
    from fastapi import FastAPI
    from hindsight_api.api import mcp as mcp_mod
    from hindsight_api.config import clear_config_cache

    env = env or {}
    saved = {k: os.environ.get(k) for k in env}
    saved_token = mcp_mod.MCP_AUTH_TOKEN
    os.environ.update(env)
    clear_config_cache()
    try:
        servers = mcp_mod.create_mcp_servers(memory)
        app = mcp_mod.MCPMiddleware(
            FastAPI(),
            memory=memory,
            prefix="/mcp",
            multi_bank_app=servers.multi_bank_app,
            single_bank_app=servers.single_bank_app,
            multi_bank_server=servers.multi_bank_server,
            single_bank_server=servers.single_bank_server,
            knowledge_bank_app=servers.knowledge_bank_app,
            knowledge_bank_server=servers.knowledge_bank_server,
        )
        mcp_mod.MCP_AUTH_TOKEN = auth_token
        async with AsyncExitStack() as stack:
            for a in (
                servers.multi_bank_app,
                servers.single_bank_app,
                servers.knowledge_bank_app,
            ):
                await stack.enter_async_context(a.router.lifespan_context(a))
            yield app
    finally:
        mcp_mod.MCP_AUTH_TOKEN = saved_token
        for k, v in saved.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        clear_config_cache()


class Resp:
    def __init__(
        self,
        status: int,
        headers: list[tuple[str, str]],
        body: bytes,
        open_stream: bool,
    ) -> None:
        self.status = status
        self.headers = headers
        self.body = body
        self.open_stream = open_stream

    def header(self, name: str) -> str | None:
        for k, v in self.headers:
            if k == name:
                return v
        return None

    def payloads(self) -> list[Any]:
        if (self.header("content-type") or "").startswith("application/json"):
            return [json.loads(self.body)] if self.body else []
        out = []
        for line in self.body.decode().splitlines():
            if line.startswith("data: "):
                out.append(json.loads(line[6:]))
        return out


async def asgi(
    app,
    method: str,
    path: str,
    headers: list[tuple[str, str]],
    body: bytes,
    timeout: float,
) -> Resp:
    msgs: list[dict] = []
    done = asyncio.Event()
    disconnect = asyncio.Event()
    delivered = False

    async def receive():
        nonlocal delivered
        if not delivered:
            delivered = True
            return {"type": "http.request", "body": body, "more_body": False}
        await disconnect.wait()
        return {"type": "http.disconnect"}

    async def send(m):
        msgs.append(m)
        if m["type"] == "http.response.body" and not m.get("more_body", False):
            done.set()

    raw_path, _, query = path.partition("?")
    scope = {
        "type": "http",
        "asgi": {"version": "3.0", "spec_version": "2.3"},
        "http_version": "1.1",
        "method": method,
        "scheme": "http",
        "path": raw_path,
        "raw_path": raw_path.encode(),
        "query_string": query.encode(),
        "root_path": "",
        "headers": [
            (k.lower().encode("latin-1"), v.encode("latin-1")) for k, v in headers
        ],
        "client": ("127.0.0.1", 50000),
        "server": ("testserver", 80),
        "state": {},
    }
    task = asyncio.create_task(app(scope, receive, send))
    try:
        await asyncio.wait_for(done.wait(), timeout)
        open_stream = False
    except TimeoutError:
        open_stream = True
    disconnect.set()
    try:
        await asyncio.wait_for(task, 10)
    except TimeoutError:
        task.cancel()
    start = next((m for m in msgs if m["type"] == "http.response.start"), None)
    if start is None:
        raise RuntimeError(f"{method} {path}: no response start")
    resp_headers = [
        (k.decode("latin-1"), v.decode("latin-1")) for k, v in start.get("headers", [])
    ]
    data = b"".join(
        m.get("body", b"") for m in msgs if m["type"] == "http.response.body"
    )
    return Resp(start["status"], resp_headers, data, open_stream)


def jbytes(obj: Any) -> bytes:
    return json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode()


class Case:
    def __init__(self, app, name: str, about: str, server: str) -> None:
        self.app = app
        self.name = name
        self.about = about
        self.server = server
        self.sids: dict[bytes, bytes] = {}
        self.parts: list[bytes] = []
        self.n = 0
        self.next_id = 1

    def _sid(self, sid: str) -> None:
        b = sid.encode()
        if b and b not in self.sids:
            self.sids[b] = f"<sid-{len(self.sids) + 1}>".encode()

    def mask(self, data: bytes) -> bytes:
        for real, label in self.sids.items():
            data = data.replace(real, label)
        stray = SID_RE.search(data)
        if stray:
            raise RuntimeError(f"{self.name}: unmasked 32-hex token {stray.group(0)!r}")
        return data

    async def http(
        self,
        method: str,
        path: str,
        headers: list[tuple[str, str]] = (),
        body: bytes = b"",
        *,
        note: str = "",
        record: bool = True,
        timeout: float = 15.0,
    ) -> Resp:
        headers = list(headers)
        for k, v in headers:
            if k.lower() == "mcp-session-id":
                self._sid(v)
        r = await asgi(self.app, method, path, headers, body, timeout)
        sid = r.header("mcp-session-id")
        if sid:
            self._sid(sid)
        if record:
            self.n += 1
            out = [
                f"=== request {self.n}" + (f": {note}" if note else ""),
                f"{method} {path}",
            ]
            out += [f"{k}: {v}" for k, v in headers]
            req = "\n".join(out).encode() + b"\n\n" + body + b"\n"
            out = [f"=== response {self.n}", str(r.status)]
            out += [f"{k}: {v}" for k, v in r.headers]
            if r.open_stream:
                out.append(
                    "(stream still open after the read window; client disconnected)"
                )
            resp = "\n".join(out).encode() + b"\n\n" + r.body + b"\n"
            self.parts.append(req + resp)
        return r

    async def rpc(
        self,
        path: str,
        method: str,
        params: Any = None,
        *,
        sid: str | None = None,
        version: str | None = None,
        headers: list[tuple[str, str]] = (),
        notification: bool = False,
        note: str = "",
        record: bool = True,
    ) -> Resp:
        msg: dict[str, Any] = {"jsonrpc": "2.0"}
        if not notification:
            msg["id"] = self.next_id
            self.next_id += 1
        msg["method"] = method
        if params is not None:
            msg["params"] = params
        h = [("accept", ACCEPT_BOTH), ("content-type", "application/json")]
        if sid:
            h.append(("mcp-session-id", sid))
        if version:
            h.append(("mcp-protocol-version", version))
        h += list(headers)
        return await self.http("POST", path, h, jbytes(msg), note=note, record=record)

    async def open(
        self,
        path: str,
        *,
        version: str = "2025-06-18",
        headers: list[tuple[str, str]] = (),
        record: bool = False,
        strict: bool = True,
    ) -> tuple[str | None, str | None]:
        params = {
            "protocolVersion": version,
            "capabilities": {},
            "clientInfo": CLIENT_INFO,
        }
        r = await self.rpc(
            path,
            "initialize",
            params,
            headers=headers,
            note="initialize",
            record=record,
        )
        if r.status != 200 and not strict:
            return None, None
        if r.status != 200:
            raise RuntimeError(
                f"{self.name}: initialize {path} -> {r.status} {r.body!r}"
            )
        sid = r.header("mcp-session-id")
        negotiated = r.payloads()[0]["result"]["protocolVersion"]
        await self.rpc(
            path,
            "notifications/initialized",
            sid=sid,
            version=negotiated,
            headers=headers,
            notification=True,
            note="initialized",
            record=record,
        )
        return sid, negotiated

    async def call(
        self,
        path: str,
        sid,
        version,
        name: str,
        args: Any,
        *,
        headers=(),
        note: str = "",
    ) -> Resp:
        params: dict[str, Any] = {"name": name}
        if args is not ...:
            params["arguments"] = args
        return await self.rpc(
            path,
            "tools/call",
            params,
            sid=sid,
            version=version,
            headers=headers,
            note=note or f"{name} {args!r}",
        )

    def render(self) -> bytes:
        head = f"# {self.name}: {self.about}\n# server: {self.server}\n\n".encode()
        return self.mask(head + b"".join(self.parts) + b"=== end\n")


CALLS_02 = [
    ("get_memory", {"memory_id": "x"}),
    ("get_memory", {"memory_id": "missing"}),
    ("get_memory", {"memory_id": "boom"}),
    ("get_memory", {"memory_id": "x", "explanation": "extra arg"}),
    ("get_memory", {}),
    ("list_tags", {"limit": -1}),
    ("list_tags", {"limit": 5000}),
    ("list_tags", {"limit": "7"}),
    ("no_such_tool", {}),
    ("get_knowledge_base_tree", {}),
]


def mask_sids(data: bytes) -> bytes:
    labels: dict[bytes, bytes] = {}
    for m in SID_RE.finditer(data):
        labels.setdefault(m.group(0), f"<sid-{len(labels) + 1}>".encode())
    for real, label in labels.items():
        data = data.replace(real, label)
    return data


async def replay_02() -> bytes:
    import httpx

    log: list[bytes] = []
    async with (
        served(engine_02()) as app,
        httpx.AsyncClient(
            transport=httpx.ASGITransport(app=app), base_url="http://t"
        ) as c,
    ):
        for label, path in (
            ("multi", "/mcp/"),
            ("single", "/mcp/b1/"),
            ("instr", "/mcp/withinstr/"),
        ):
            h = {"accept": ACCEPT_BOTH, "content-type": "application/json"}
            init = {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2025-06-18",
                    "capabilities": {},
                    "clientInfo": {"name": "dump", "version": "0"},
                },
            }
            r = await c.post(path, json=init, headers=h)
            log.append(f"### {label} initialize\n".encode() + r.content + b"\n")
            h["mcp-session-id"] = r.headers["mcp-session-id"]
            await c.post(
                path,
                json={"jsonrpc": "2.0", "method": "notifications/initialized"},
                headers=h,
            )
            if label == "instr":
                continue
            for i, (name, args) in enumerate(CALLS_02):
                body = {
                    "jsonrpc": "2.0",
                    "id": 10 + i,
                    "method": "tools/call",
                    "params": {"name": name, "arguments": args},
                }
                r = await c.post(path, json=body, headers=h)
                log.append(
                    f"### {label} {name} {args!r} -> {r.status_code}\n".encode()
                    + r.content
                    + b"\n"
                )
        r = await c.get("/mcp/")
        log.append(
            f"### GET probe -> {r.status_code} {dict(r.headers)}\n".encode()
            + r.content
            + b"\n"
        )
        r = await c.post(
            "/mcp/b1/",
            json={"jsonrpc": "2.0", "id": 1, "method": "tools/list"},
            headers={"content-type": "application/json"},
        )
        log.append(
            f"### POST no-session no-accept -> {r.status_code} {dict(r.headers)}\n".encode()
            + r.content
            + b"\n"
        )
        r = await c.post(
            "/mcp",
            json={
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": {
                    "protocolVersion": "2099-01-01",
                    "capabilities": {},
                    "clientInfo": {"name": "d", "version": "0"},
                },
            },
            headers={"content-type": "application/json"},
        )
        log.append(
            f"### POST /mcp no slash, unknown protocol -> {r.status_code} {dict(r.headers)}\n".encode()
            + r.content
            + b"\n"
        )
    return mask_sids(b"".join(log))


KB_OFF = "kb-off (HINDSIGHT_API_ENABLE_KB=false), stateful, echo engine"
VERSIONS = [
    "2024-10-07",
    "2024-11-05",
    "2025-03-26",
    "2025-06-18",
    "2025-11-25",
    "2026-07-28",
    "2099-01-01",
]


async def c_initialize(c: Case) -> None:
    for path in ("/mcp/", "/mcp/b1/"):
        await c.open(path, record=True)


async def c_protocol_versions(c: Case) -> None:
    base = {"capabilities": {}, "clientInfo": CLIENT_INFO}
    for v in VERSIONS:
        await c.rpc(
            "/mcp/",
            "initialize",
            {"protocolVersion": v, **base},
            note=f"protocolVersion {v}",
        )
    await c.rpc("/mcp/", "initialize", base, note="protocolVersion missing")
    await c.rpc(
        "/mcp/",
        "initialize",
        {"protocolVersion": 20250618, **base},
        note="protocolVersion not a string",
    )
    await c.rpc(
        "/mcp/",
        "initialize",
        {"protocolVersion": "2025-06-18"},
        note="no capabilities, no clientInfo",
    )


async def c_protocol_header(c: Case) -> None:
    sid, v = await c.open("/mcp/")
    await c.rpc(
        "/mcp/", "ping", sid=sid, version=None, note="no mcp-protocol-version header"
    )
    await c.rpc("/mcp/", "ping", sid=sid, version=v, note="header = negotiated version")
    await c.rpc(
        "/mcp/",
        "ping",
        sid=sid,
        version="2025-03-26",
        note="header = another supported version",
    )
    await c.rpc(
        "/mcp/",
        "ping",
        sid=sid,
        version="1999-01-01",
        note="header = unsupported version",
    )


async def c_jsonrpc(c: Case) -> None:
    sid, v = await c.open("/mcp/")
    h = [
        ("accept", ACCEPT_BOTH),
        ("content-type", "application/json"),
        ("mcp-session-id", sid),
        ("mcp-protocol-version", v),
    ]
    await c.rpc("/mcp/", "ping", sid=sid, version=v, note="ping")
    await c.rpc("/mcp/", "no/such_method", sid=sid, version=v, note="unknown method")
    await c.rpc(
        "/mcp/",
        "notifications/no_such",
        sid=sid,
        version=v,
        notification=True,
        note="unknown notification",
    )
    await c.http(
        "POST", "/mcp/", h, b'{"jsonrpc":"2.0","id":7,"method":', note="malformed JSON"
    )
    await c.http(
        "POST",
        "/mcp/",
        h,
        jbytes([{"jsonrpc": "2.0", "id": 8, "method": "ping"}]),
        note="batch array",
    )
    await c.http(
        "POST",
        "/mcp/",
        h,
        jbytes({"id": 9, "method": "ping"}),
        note="no jsonrpc member",
    )
    await c.http(
        "POST",
        "/mcp/",
        h,
        jbytes({"jsonrpc": "2.0", "id": 10, "result": {}}),
        note="a response, unsolicited",
    )
    await c.http("POST", "/mcp/", h, b"", note="empty body")
    await c.rpc(
        "/mcp/",
        "prompts/list",
        {"cursor": "nonsense"},
        sid=sid,
        version=v,
        note="list with a bad cursor",
    )
    await c.rpc(
        "/mcp/",
        "server/discover",
        {},
        sid=sid,
        version=v,
        note="server/discover in a legacy session",
    )
    await c.http(
        "POST",
        "/mcp/",
        h[:2],
        jbytes({"jsonrpc": "2.0", "id": 11, "method": "server/discover"}),
        note="server/discover without a session",
    )


async def c_empty_lists(c: Case) -> None:
    for path in ("/mcp/", "/mcp/b1/"):
        sid, v = await c.open(path)
        for method in ("prompts/list", "resources/list", "resources/templates/list"):
            await c.rpc(path, method, sid=sid, version=v, note=method)
        await c.rpc(
            path,
            "prompts/get",
            {"name": "x"},
            sid=sid,
            version=v,
            note="prompts/get unknown",
        )
        await c.rpc(
            path,
            "resources/read",
            {"uri": "x://y"},
            sid=sid,
            version=v,
            note="resources/read unknown",
        )
        await c.rpc(
            path,
            "logging/setLevel",
            {"level": "debug"},
            sid=sid,
            version=v,
            note="logging/setLevel",
        )
        await c.rpc(
            path,
            "completion/complete",
            {
                "ref": {"type": "ref/prompt", "name": "x"},
                "argument": {"name": "a", "value": ""},
            },
            sid=sid,
            version=v,
            note="completion/complete",
        )


async def c_session_lifecycle(c: Case) -> None:
    sid, v = await c.open("/mcp/b1/")
    await c.rpc(
        "/mcp/b1/", "tools/list", sid="0" * 32, version=v, note="unknown session id"
    )
    await c.rpc(
        "/mcp/b1/",
        "tools/list",
        version=v,
        note="no session id after initialize elsewhere",
    )
    await c.http(
        "GET",
        "/mcp/b1/",
        [
            ("accept", "text/event-stream"),
            ("mcp-session-id", sid),
            ("mcp-protocol-version", v),
        ],
        note="GET stream with the session",
        timeout=0.5,
    )
    await c.http(
        "GET",
        "/mcp/b1/",
        [
            ("accept", "application/json"),
            ("mcp-session-id", sid),
            ("mcp-protocol-version", v),
        ],
        note="GET with the session, JSON accept",
        timeout=0.5,
    )
    await c.http(
        "DELETE",
        "/mcp/b1/",
        [("mcp-session-id", sid), ("mcp-protocol-version", v)],
        note="DELETE session",
    )
    await c.rpc("/mcp/b1/", "ping", sid=sid, version=v, note="ping after DELETE")
    await c.http(
        "DELETE",
        "/mcp/b1/",
        [("mcp-protocol-version", v)],
        note="DELETE without session id",
    )
    await c.http("PUT", "/mcp/b1/", [("mcp-protocol-version", v)], note="PUT")


async def c_get_probe(c: Case) -> None:
    for path in ("/mcp", "/mcp/", "/mcp/b1/", "/mcp/kb/k1/"):
        await c.http("GET", path, [], note="GET without session")
    await c.http(
        "GET",
        "/mcp/",
        [("accept", "text/event-stream")],
        note="GET, SSE accept, no session",
    )
    await c.http(
        "GET",
        "/mcp/",
        [("mcp-session-id", "0" * 32), ("accept", "text/event-stream")],
        note="GET with an unknown session id",
        timeout=0.5,
    )
    await c.http("HEAD", "/mcp/", [], note="HEAD without session")
    await c.http("OPTIONS", "/mcp/", [], note="OPTIONS without session")


async def c_accept(c: Case) -> None:
    init = jbytes(
        {
            "jsonrpc": "2.0",
            "id": 1,
            "method": "initialize",
            "params": {
                "protocolVersion": "2025-06-18",
                "capabilities": {},
                "clientInfo": CLIENT_INFO,
            },
        }
    )
    for accept in (
        None,
        "application/json",
        "text/event-stream",
        "*/*",
        "text/event-stream, application/json",
    ):
        h = [("content-type", "application/json")] + (
            [("accept", accept)] if accept is not None else []
        )
        await c.http("POST", "/mcp/", h, init, note=f"accept {accept!r}")
    await c.http(
        "POST", "/mcp/", [("accept", ACCEPT_BOTH)], init, note="no content-type"
    )
    await c.http(
        "POST",
        "/mcp/",
        [("accept", ACCEPT_BOTH), ("content-type", "text/plain")],
        init,
        note="content-type text/plain",
    )
    await c.http(
        "POST",
        "/mcp/",
        [("accept", ACCEPT_BOTH), ("content-type", "application/json; charset=utf-8")],
        init,
        note="content-type with charset",
    )


async def c_routing(c: Case) -> None:
    for path, h in (
        ("/mcp", []),
        ("/mcp/b1", []),
        ("/mcp/b1/extra/", []),
        ("/mcp/kb/", []),
        ("/mcp/kb/k1/", []),
        ("/mcp/sse/", []),
        ("/mcp/messages/", []),
        ("/mcp/", [("x-bank-id", "hdr-bank")]),
        ("/mcp/b1/", [("x-bank-id", "hdr-bank")]),
        ("/mcp/alias-b/", []),
        ("/mcp/", [("x-bank-id", "alias-b")]),
    ):
        sid, v = await c.open(path, headers=h, record=True, strict=False)
        if v is not None:
            await c.call(
                path,
                sid,
                v,
                "list_tags",
                {},
                headers=h,
                note=f"list_tags on {path} {h}",
            )
    await c.http(
        "POST",
        "/mcpx/",
        [("accept", ACCEPT_BOTH), ("content-type", "application/json")],
        b"{}",
        note="outside the prefix: inner app",
    )


def tool_names(r: Resp) -> list[str]:
    return [t["name"] for t in r.payloads()[0]["result"]["tools"]]


async def c_tools_list_names(c: Case) -> None:
    lines = []
    for path, h in (
        ("/mcp/", []),
        ("/mcp/b1/", []),
        ("/mcp/kb/k1/", []),
        ("/mcp/", [("x-bank-id", "gated")]),
        ("/mcp/gated/", []),
        ("/mcp/nonetools/", []),
    ):
        sid, v = await c.open(path, headers=h)
        r = await c.rpc(path, "tools/list", sid=sid, version=v, headers=h, record=False)
        names = tool_names(r)
        lines.append(f"{path} {h}: {len(names)} {names}")
    c.parts.append(
        (
            "=== tools/list names per endpoint (bodies not kept: see ../*-tools-list.wire.json)\n"
            + "\n".join(lines)
            + "\n"
        ).encode()
    )


async def c_unknown_tools(c: Case) -> None:
    for path in ("/mcp/", "/mcp/b1/"):
        sid, v = await c.open(path)
        for name in (
            "no_such_tool",
            "list_knowledge_banks",
            "search_knowledge_bank",
            "list_banks",
            "get_bank_stats",
            "create_bank",
            "",
            "Retain",
            "get_knowledge_base_tree",
            "search_knowledge_base",
        ):
            args: Any = (
                {"query": "q"}
                if name in ("search_knowledge_base", "search_knowledge_bank")
                else {}
            )
            if name == "create_bank":
                args = {"bank_id": "nb"}
            await c.call(path, sid, v, name, args)
        await c.rpc(
            path,
            "tools/call",
            {"arguments": {}},
            sid=sid,
            version=v,
            note="tools/call without a name",
        )


async def c_bank_gate(c: Case) -> None:
    sid, v = await c.open("/mcp/", headers=[("x-bank-id", "gated")])
    h = [("x-bank-id", "gated")]
    for name, args in (
        ("recall", {"query": "q"}),
        ("get_knowledge_base_tree", {}),
        ("get_page_tree", {}),
        ("retain", {"content": "c"}),
        ("retain", {"content": "c", "bank_id": "other"}),
        ("list_banks", {}),
    ):
        await c.call("/mcp/", sid, v, name, args, headers=h)
    sid, v = await c.open("/mcp/other/")
    await c.call("/mcp/other/", sid, v, "list_tags", {})
    sid, v = await c.open("/mcp/", headers=[("x-bank-id", "other")])
    await c.call(
        "/mcp/",
        sid,
        v,
        "get_page_tree",
        {"bank_id": "gated"},
        headers=[("x-bank-id", "other")],
    )
    sid, v = await c.open("/mcp/nonetools/")
    await c.call("/mcp/nonetools/", sid, v, "recall", {"query": "q"})


async def c_validation(c: Case) -> None:
    cases_multi: list[tuple[str, Any]] = [
        ("get_memory", {}),
        ("get_memory", {"memory_id": None}),
        ("get_memory", {"memory_id": 5}),
        ("list_tags", {"limit": -1}),
        ("list_tags", {"limit": "abc"}),
        ("list_tags", {"limit": 7.5}),
        ("list_tags", {"limit": None}),
        ("list_tags", {"limit": [1]}),
        ("list_tags", {"offset": -3, "limit": -1}),
        ("list_memories", {"tags_match": "bogus"}),
        ("list_operations", {"limit": 0}),
        ("list_mental_models", {"limit": 0}),
        ("retain", {"content": "c", "metadata": {"k": 1}}),
        ("retain", {"content": "c", "tags": "a"}),
        ("retain", {"content": "c", "tags": '"a"'}),
        ("retain", {"content": "c", "tags": "[1, 2]"}),
        ("retain", {"content": "c", "update_mode": "merge"}),
        (
            "create_mental_model",
            {"name": "n", "source_query": "q", "trigger": {"bogus": 1}},
        ),
        (
            "create_mental_model",
            {
                "name": "n",
                "source_query": "q",
                "trigger": {"refresh_after_consolidation": "x"},
            },
        ),
        (
            "create_mental_model",
            {"name": "n", "source_query": "q", "trigger": "not json"},
        ),
        ("recall", {"query": "q", "tags_match": "nope"}),
        ("recall", {"query": "q", "types": "world"}),
        ("get_memory", "not an object"),
        ("get_memory", ...),
        ("get_memory", None),
    ]
    sid, v = await c.open("/mcp/")
    for name, args in cases_multi:
        await c.call("/mcp/", sid, v, name, args)
    sid, v = await c.open("/mcp/b1/")
    for name, args in (
        ("get_memory", {}),
        ("list_tags", {"limit": -1}),
        ("get_memory", {"memory_id": "x", "bank_id": "b2"}),
    ):
        await c.call("/mcp/b1/", sid, v, name, args)


BOOLS: list[Any] = [
    True,
    False,
    "true",
    "false",
    "True",
    "FALSE",
    "yes",
    "no",
    "on",
    "off",
    "1",
    "0",
    "t",
    "f",
    "y",
    "n",
    1,
    0,
    1.0,
    0.0,
    2,
    "maybe",
    "",
    None,
    [],
    {},
]
INTS: list[Any] = [
    "7",
    " 7 ",
    7.0,
    True,
    False,
    "7.0",
    "1e2",
    1e2,
    "0x10",
    "1_000",
    "-0",
    2**63,
    "٧",
]


async def c_coercion(c: Case) -> None:
    sid, v = await c.open("/mcp/")
    for val in BOOLS:
        await c.call(
            "/mcp/",
            sid,
            v,
            "list_operations",
            {"exclude_parents": val},
            note=f"bool exclude_parents={val!r}",
        )
    for val in INTS:
        await c.call(
            "/mcp/", sid, v, "list_tags", {"limit": val}, note=f"int limit={val!r}"
        )
    for args in (
        {"limit": 5000},
        {"limit": 1000},
        {"limit": 1001, "offset": "3"},
    ):
        await c.call("/mcp/", sid, v, "list_tags", args)
    await c.call("/mcp/", sid, v, "list_operations", {"limit": 500})
    await c.call("/mcp/", sid, v, "list_operations", {})
    for lim in (0, -5, 7, 50, 51, 999, "12"):
        await c.call("/mcp/", sid, v, "search_pages", {"query": "q", "limit": lim})
    for args in (
        {"tags": '["a","b"]'},
        {"tags": "[]"},
        {"tags": ' ["a"] '},
        {"tags": ["a", "b"], "tags_match": "all_strict"},
        {"q": 5},
        {"q": None, "type": "world"},
        {"type": "nonsense"},
    ):
        await c.call("/mcp/", sid, v, "list_memories", args)
    for args in (
        {"content": "c", "metadata": '{"k":"v"}'},
        {"content": "c", "metadata": "[1]"},
        {
            "content": "c",
            "tags": '["x"]',
            "explanation": "dropped",
            "Content": "dropped too",
        },
        {"content": "   "},
        {"content": "c", "timestamp": "2024-01-15"},
        {"content": "c", "timestamp": "20240115T1030"},
        {"content": "c", "timestamp": "2024-01-15T10:30:00Z"},
        {"content": "c", "timestamp": "2024-01-15T10:30:00.123456789+0530"},
        {"content": "c", "timestamp": "2024-W03-1"},
        {"content": "c", "timestamp": "bad"},
        {"content": "c", "timestamp": "0001-01-01T00:00:00Z"},
        {"content": "c", "timestamp": ""},
        {
            "content": "c",
            "context": None,
            "document_id": "d1",
            "strategy": "exact",
            "update_mode": "append",
        },
    ):
        await c.call("/mcp/", sid, v, "retain", args)
    for args in (
        {"query": "q"},
        {
            "query": "q",
            "budget": "MID",
            "types": '["world"]',
            "tags": ["t"],
            "include_chunks": "yes",
        },
        {"query": "q", "budget": "bogus"},
        {
            "query": "q",
            "budget": "bogus",
            "tags": ["t"],
            "tag_groups": [{"tags": ["a"]}],
        },
        {"query": "q", "tag_groups": '[{"tags": ["a"], "match": "all"}]'},
        {"query": "q", "query_timestamp": "2024-01-15"},
        {"query": "q", "query_timestamp": "bad"},
        {"query": "q", "rerank": {"prune": True}},
        {"query": "q", "min_scores": {"nonsense": 1}},
        {"query": "boom"},
    ):
        await c.call("/mcp/", sid, v, "recall", args)
    for args in (
        {"query": "q"},
        {
            "query": "q",
            "budget": "bogus",
            "include_based_on": "true",
            "include_trace": 1,
        },
        {
            "query": "q",
            "response_schema": '{"type":"object"}',
            "tags": ["t"],
            "tags_match": "exact",
        },
        {"query": "boom"},
    ):
        await c.call("/mcp/", sid, v, "reflect", args)
    for args in (
        {"memory_id": "m1", "restore": "true", "reason": "r"},
        {"memory_id": "m1"},
    ):
        await c.call("/mcp/", sid, v, "invalidate_memory", args)
    await c.call(
        "/mcp/",
        sid,
        v,
        "update_memory",
        {
            "memory_id": "m1",
            "occurred_start": "2024-01-15",
            "entities": '["e1"]',
            "resolve_entities": "no",
        },
    )
    sid, v = await c.open("/mcp/b1/")
    for name, args in (
        (
            "list_operations",
            {"exclude_parents": "on", "status": "pending", "type": "retain"},
        ),
        ("list_tags", {"limit": "7", "bank_id": "ignored"}),
        ("retain", {"content": "c", "timestamp": "2024-01-15T10:30:00Z"}),
        ("recall", {"query": "q", "budget": "low"}),
        ("reflect", {"query": "q"}),
        ("get_bank", {}),
    ):
        await c.call("/mcp/b1/", sid, v, name, args)


async def c_tool_errors(c: Case) -> None:
    for path in ("/mcp/", "/mcp/b1/"):
        sid, v = await c.open(path)
        for name, args in (
            ("get_memory", {"memory_id": "boom"}),
            ("get_memory", {"memory_id": "value-error"}),
            ("get_memory", {"memory_id": "missing"}),
            ("get_mental_model", {"mental_model_id": "missing"}),
            ("delete_directive", {"directive_id": "missing"}),
            ("delete_mental_model", {"mental_model_id": "missing"}),
            ("clear_mental_model", {"mental_model_id": "missing"}),
            ("get_page", {"page_id": "missing"}),
            ("get_bank", {}),
            ("list_mental_models", {"tags": ["boom"]}),
            ("list_directives", {"tags": ["value-error"]}),
            ("recall", {"query": "boom"}),
            ("recall", {"query": "q", "tags": ["a"], "tag_groups": [{"tags": ["b"]}]}),
            ("reflect", {"query": "boom"}),
            ("retain", {"content": "boom"}),
            ("retain", {"content": ""}),
            ("sync_retain", {"content": "boom"}),
            ("create_mental_model", {"name": " ", "source_query": "q"}),
            ("create_mental_model", {"name": "n", "source_query": " "}),
            (
                "create_mental_model",
                {"name": "n", "source_query": "q", "max_tokens": 100},
            ),
            (
                "create_mental_model",
                {"name": "n", "source_query": "q", "tags_match": "bad"},
            ),
            ("update_page_node", {"node_id": "n1"}),
            ("create_page", {"name": "boom", "source_query": "q"}),
        ):
            await c.call(path, sid, v, name, args)
        if path == "/mcp/":
            for name, args in (
                ("list_banks", {"query": "boom"}),
                ("get_bank_stats", {"bank_id": "boom"}),
                ("create_bank", {"bank_id": "boom"}),
            ):
                await c.call(path, sid, v, name, args)


async def c_instructions(c: Case) -> None:
    for path, h in (
        ("/mcp/withinstr/", []),
        ("/mcp/blankinstr/", []),
        ("/mcp/intinstr/", []),
        ("/mcp/failinstr/", []),
        ("/mcp/", [("x-bank-id", "withinstr")]),
        ("/mcp/b1/", []),
    ):
        await c.open(path, headers=h, record=True)


async def c_audit(c: Case, engine: EchoEngine) -> None:
    sid, v = await c.open("/mcp/")
    for name, args in (
        ("delete_directive", {"directive_id": "d1", "extra": "kept in request"}),
        ("recall", {"query": "q"}),
        ("list_tags", {}),
        ("get_memory", {"memory_id": "boom"}),
    ):
        await c.call("/mcp/", sid, v, name, args)
    sid, v = await c.open("/mcp/b1/")
    await c.call("/mcp/b1/", sid, v, "retain", {"content": "c"})
    lines = []
    for e in engine.audit_logger.entries:
        d = {
            k: getattr(e, k, None)
            for k in ("action", "transport", "bank_id", "request", "response")
        }
        d["started_at"] = "<utc now>" if getattr(e, "started_at", None) else None
        d["ended_at"] = "<utc now>" if getattr(e, "ended_at", None) else None
        lines.append(json.dumps(norm(d), ensure_ascii=False, indent=1))
    c.parts.append(
        b"=== audit entries (AuditEntry fields; timestamps masked)\n"
        + "\n".join(lines).encode()
        + b"\n"
    )


async def c_auth_legacy(c: Case) -> None:
    init = jbytes(
        {
            "jsonrpc": "2.0",
            "id": 1,
            "method": "initialize",
            "params": {
                "protocolVersion": "2025-06-18",
                "capabilities": {},
                "clientInfo": CLIENT_INFO,
            },
        }
    )
    base = [("accept", ACCEPT_BOTH), ("content-type", "application/json")]
    for auth in (
        None,
        "Bearer wrong",
        "bearer tok-legacy",
        "Bearer tok-legacy",
        "tok-legacy",
        "Bearer  tok-legacy ",
        "Basic dG9rOg==",
        "Bearer ",
    ):
        h = base + ([("authorization", auth)] if auth is not None else [])
        await c.http("POST", "/mcp/b1/", h, init, note=f"authorization {auth!r}")
    await c.http("GET", "/mcp/", [], note="GET probe, no authorization")
    await c.http(
        "GET",
        "/mcp/",
        [("mcp-session-id", "0" * 32)],
        note="GET with a session id, no authorization",
    )
    await c.http("DELETE", "/mcp/", [], note="DELETE, no authorization")


async def tenant_auth(ctx):
    from hindsight_api.extensions.tenant import AuthenticationError

    if ctx.api_key == "good":
        ctx.tenant_id = "t1"
        ctx.api_key_id = "k1"
        return
    if ctx.api_key is None:
        raise AuthenticationError(
            "API key required", headers={"WWW-Authenticate": 'Bearer realm="hindsight"'}
        )
    raise AuthenticationError('invalid key "' + ctx.api_key + '" — нет')


async def c_auth_tenant(c: Case) -> None:
    init = jbytes(
        {
            "jsonrpc": "2.0",
            "id": 1,
            "method": "initialize",
            "params": {
                "protocolVersion": "2025-06-18",
                "capabilities": {},
                "clientInfo": CLIENT_INFO,
            },
        }
    )
    base = [("accept", ACCEPT_BOTH), ("content-type", "application/json")]
    for auth in (None, "Bearer bad", "Bearer good", "good"):
        h = base + ([("authorization", auth)] if auth is not None else [])
        await c.http("POST", "/mcp/", h, init, note=f"authorization {auth!r}")
    await c.http("GET", "/mcp/b1/", [], note="GET probe, no authorization")


async def c_global_allowlist(c: Case) -> None:
    for path in ("/mcp/", "/mcp/b1/"):
        sid, v = await c.open(path)
        r = await c.rpc(path, "tools/list", sid=sid, version=v, note="tools/list")
        del r
        for name, args in (
            ("retain", {"content": "c"}),
            ("get_knowledge_base_tree", {}),
            ("recall", {"query": "q"}),
        ):
            await c.call(path, sid, v, name, args)


async def c_stateless(c: Case) -> None:
    path = "/mcp/b1/"
    await c.open(path, record=True)
    await c.rpc(
        path,
        "tools/call",
        {"name": "list_tags", "arguments": {"limit": "7"}},
        version="2025-06-18",
        note="tools/call, no session, no initialize",
    )
    await c.rpc(
        path,
        "tools/list",
        note="tools/list, no session, no version header",
        record=False,
    )
    await c.http(
        "GET",
        path,
        [("accept", "text/event-stream")],
        note="GET without session (probe)",
    )
    await c.http(
        "GET",
        path,
        [("accept", "text/event-stream"), ("mcp-session-id", "0" * 32)],
        note="GET with a session id",
        timeout=0.5,
    )
    await c.http(
        "DELETE", path, [("mcp-session-id", "0" * 32)], note="DELETE with a session id"
    )
    await c.rpc(
        "/mcp/",
        "initialize",
        {
            "protocolVersion": "2099-01-01",
            "capabilities": {},
            "clientInfo": CLIENT_INFO,
        },
        note="initialize, unknown version",
    )


STATELESS = {"HINDSIGHT_API_MCP_STATELESS": "true"}
ALLOWLIST = {
    "HINDSIGHT_API_MCP_ENABLED_TOOLS": "recall, get_knowledge_base_tree ,list_banks"
}

# (file stem, about, engine options, env, legacy token, case function)
CASES: list[tuple[str, str, dict, dict, str | None, Any]] = [
    (
        "01-initialize",
        "initialize + notifications/initialized on multi and single: SSE framing and headers",
        {},
        {},
        None,
        c_initialize,
    ),
    (
        "02-protocol-versions",
        "protocolVersion negotiation on initialize",
        {},
        {},
        None,
        c_protocol_versions,
    ),
    (
        "03-protocol-header",
        "mcp-protocol-version header on requests after initialize",
        {},
        {},
        None,
        c_protocol_header,
    ),
    (
        "04-jsonrpc",
        "JSON-RPC edge cases: unknown method, malformed JSON, batch, missing members",
        {},
        {},
        None,
        c_jsonrpc,
    ),
    (
        "05-empty-lists",
        "prompts/resources/logging/completion methods FastMCP answers",
        {},
        {},
        None,
        c_empty_lists,
    ),
    (
        "06-session-lifecycle",
        "unknown session, GET stream, DELETE, methods",
        {},
        {},
        None,
        c_session_lifecycle,
    ),
    (
        "07-get-probe",
        "GET without a session id is answered by the middleware",
        {},
        {},
        None,
        c_get_probe,
    ),
    (
        "08-accept",
        "Accept and Content-Type handling on POST initialize",
        {},
        {},
        None,
        c_accept,
    ),
    (
        "09-routing",
        "path routing multi/single/kb, X-Bank-Id, alias resolved once at the edge (alias-b -> real-b)",
        {},
        {},
        None,
        c_routing,
    ),
    (
        "10-tools-list-names",
        "tools/list names per endpoint and bank gate",
        {},
        {},
        None,
        c_tools_list_names,
    ),
    (
        "11-unknown-tools",
        "unknown, hidden (KB off), multi-only and renamed tool names",
        {},
        {},
        None,
        c_unknown_tools,
    ),
    (
        "12-bank-gate",
        "bank config mcp_enabled_tools gates by the session bank",
        {},
        {},
        None,
        c_bank_gate,
    ),
    (
        "13-validation",
        "argument validation errors (isError true)",
        {},
        {},
        None,
        c_validation,
    ),
    (
        "14-coercion",
        "lax coercion of scalar, JSON-string and dropped arguments; engine echoes what it got",
        {},
        {},
        None,
        c_coercion,
    ),
    (
        "15-tool-errors",
        "tool-level errors returned as success payloads, per variant",
        {},
        {},
        None,
        c_tool_errors,
    ),
    (
        "16-instructions",
        "bank mcp_server_instructions on initialize",
        {},
        {},
        None,
        c_instructions,
    ),
    (
        "17-audit",
        "audit rows written for audited tools (AuditStub)",
        {"audit": True},
        {},
        None,
        c_audit,
    ),
    (
        "18-auth-legacy",
        "legacy HINDSIGHT_API_MCP_AUTH_TOKEN=tok-legacy: 401 bodies",
        {},
        {},
        "tok-legacy",
        c_auth_legacy,
    ),
    (
        "19-auth-tenant",
        "tenant extension authenticate_mcp raising AuthenticationError",
        {"tenant_auth": tenant_auth},
        {},
        None,
        c_auth_tenant,
    ),
    (
        "20-global-allowlist",
        "HINDSIGHT_API_MCP_ENABLED_TOOLS=recall, get_knowledge_base_tree ,list_banks",
        {},
        ALLOWLIST,
        None,
        c_global_allowlist,
    ),
    (
        "21-stateless",
        "HINDSIGHT_API_MCP_STATELESS=true",
        {},
        STATELESS,
        None,
        c_stateless,
    ),
]


async def run_cases(out: Path) -> list[str]:
    written = []
    for stem, about, eopts, env, token, fn in CASES:
        engine = EchoEngine(**eopts)
        server = KB_OFF + "".join(f", {k}={v}" for k, v in env.items())
        if token:
            server += f", HINDSIGHT_API_MCP_AUTH_TOKEN={token}"
        async with served(engine, env, token) as app:
            c = Case(app, stem, about, server)
            if fn is c_audit:
                await fn(c, engine)
            else:
                await fn(c)
        (out / f"{stem}.wire").write_bytes(c.render())
        written.append(stem)
    return written


README = """# MCP edge cases on the production freeze (P5.0b)

Generated by `tools/mcpcapture/edge_cases.py`; do not edit. Check: `$REF_PY -I tools/mcpcapture/edge_cases.py --check`.

hindsight-api-slim 1.3.3, fastmcp 4.2.6, mcp 2.3.0, pydantic 2.14.4 (`.venv-ref`, 17 F1). The real `MCPMiddleware`
and the three FastMCP apps run in process (ASGI, lifespans started) with `HINDSIGHT_API_ENABLE_KB=false`,
`PYTHONHASHSEED=0`, `TZ=UTC`, over a stub engine. Response headers are the app's own: uvicorn adds `date`,
`server` and `transfer-encoding`/`content-length` framing on a real socket.

* `02-replay.sse.txt`: research note 02's `call.py` corpus re-run unchanged (its MagicMock engine and calls).
* `<nn>-<name>.wire`: one case per file, a sequence of exchanges:
  `=== request N[: note]`, the request line, headers as sent, a blank line, the body bytes; then
  `=== response N`, the status, the response headers in order, a blank line, the body bytes exactly as sent
  (SSE `\\r\\n` framing kept). The file ends with `=== end`. Session ids are masked as `<sid-N>` by first
  appearance within a file; the setup exchanges of a session (initialize, notifications/initialized) are not
  kept unless the case is about them.
* Echo engine: every engine method answers `{"engine": <method>, "args": [...], "kwargs": {...}}` with the
  values the tool passed (datetimes as `<datetime iso>`, enums as `<Enum.NAME>`, pydantic models as
  `{"<Model>": model_dump(mode="json")}`, request contexts dropped). `recall` wraps the echo as the text of one
  `MemoryFact`, `reflect` as `ReflectResult.text`, `retain` as its `operation_id`. Sentinel argument values:
  `boom` raises `RuntimeError('relation "memory_units" does not exist')`, `value-error` raises `ValueError`,
  `missing` returns `None` (`False` for `delete_*`). Banks: `withinstr` (padded non-ASCII instructions),
  `blankinstr`, `intinstr` (non-string), `failinstr` (config lookup raises), `gated`
  (`mcp_enabled_tools = [recall, get_knowledge_base_tree, list_banks]`), `nonetools` (`[]`); alias `alias-b`
  resolves to `real-b`.
* `prodfreeze-diff.md`: what differs from research note 02 (fastmcp 3.4.11 / mcp 1.30.0), each item marked with
  the tasks it changes.

Cases:

"""


def write_readme(out: Path) -> None:
    lines = [README] + [f"* `{stem}.wire`: {about}\n" for stem, about, *_ in CASES]
    (out / "README.md").write_text("".join(lines), encoding="utf-8")
    (out / ".gitattributes").write_text("* -text\n", encoding="utf-8")


async def build(out: Path) -> None:
    out.mkdir(parents=True, exist_ok=True)
    (out / "02-replay.sse.txt").write_bytes(await replay_02())
    await run_cases(out)
    write_readme(out)
    from prodfreeze_diff import write_diff

    write_diff(out)


def compare(a: Path, b: Path) -> list[str]:
    names = sorted({p.name for p in a.iterdir()} | {p.name for p in b.iterdir()})
    return [
        n
        for n in names
        if not (a / n).exists()
        or not (b / n).exists()
        or not filecmp.cmp(a / n, b / n, shallow=False)
    ]


def main() -> int:
    reexec()
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", type=Path, default=OUT)
    ap.add_argument(
        "--check",
        action="store_true",
        help="regenerate in a temp dir and compare with --out",
    )
    args = ap.parse_args()
    args.out = args.out.resolve()
    check_versions()
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    with tempfile.TemporaryDirectory(prefix="mcpcapture-") as tmp:
        os.chdir(tmp)
        target = Path(tmp) / "out" if args.check else args.out
        if not args.check and target.exists():
            shutil.rmtree(target)
        asyncio.run(build(target))
        if args.check:
            bad = compare(target, args.out)
            if bad:
                print(
                    "edge cases differ from " + str(args.out) + ": " + ", ".join(bad),
                    file=sys.stderr,
                )
                return 1
            print(
                f"edge cases: {len(list(target.iterdir()))} files equal to {args.out}"
            )
            return 0
    RUNS_DIFF.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(args.out / "prodfreeze-diff.md", RUNS_DIFF)
    print(f"wrote {args.out} ({len(CASES)} cases) and {RUNS_DIFF}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
