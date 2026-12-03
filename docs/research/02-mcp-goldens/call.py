"""Capture raw tools/call wire output for representative cases (mock engine)."""
import asyncio
import os
import sys
import uuid
from datetime import datetime, timezone
from unittest.mock import MagicMock

OUT = sys.argv[1]
os.makedirs(OUT, exist_ok=True)

from hindsight_api.api import mcp as mcp_mod  # noqa: E402

UNIT = {
    "id": uuid.UUID("11111111-2222-3333-4444-555555555555"),
    "text": "Привет — <b> & \"q\"",
    "occurred_start": datetime(2024, 1, 15, 10, 30, tzinfo=timezone.utc),
    "score": 0.1 + 0.2,
    "big": 1e20,
    "tags": [],
    "none": None,
}


def make_memory():
    m = MagicMock()
    m._operation_validator = None

    async def _cfg(bank_id, ctx):
        return {"mcp_server_instructions": "Bank instr for " + bank_id} if bank_id == "withinstr" else {}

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
        return dict(UNIT)

    m.get_memory_unit = _get_unit

    async def _list_tags(bank, pattern=None, limit=100, offset=0, request_context=None):
        return {"items": [{"tag": "a", "count": 1}], "total": 1, "limit": limit, "offset": offset}

    m.list_tags = _list_tags
    m.audit_logger.action_allowed = lambda name: False

    return m


CALLS = [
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


async def main():
    import httpx
    from fastapi import FastAPI

    memory = make_memory()
    servers = mcp_mod.create_mcp_servers(memory)
    app = mcp_mod.MCPMiddleware(
        FastAPI(), memory=memory, prefix="/mcp",
        multi_bank_app=servers.multi_bank_app, single_bank_app=servers.single_bank_app,
        multi_bank_server=servers.multi_bank_server, single_bank_server=servers.single_bank_server,
        knowledge_bank_app=servers.knowledge_bank_app, knowledge_bank_server=servers.knowledge_bank_server,
    )
    async with servers.multi_bank_app.router.lifespan_context(servers.multi_bank_app):
        async with servers.single_bank_app.router.lifespan_context(servers.single_bank_app):
            async with servers.knowledge_bank_app.router.lifespan_context(servers.knowledge_bank_app):
                async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://t") as c:
                    log = open(f"{OUT}/calls.txt", "wb")
                    for label, path in (("multi", "/mcp/"), ("single", "/mcp/b1/"), ("instr", "/mcp/withinstr/")):
                        h = {"accept": "application/json, text/event-stream", "content-type": "application/json"}
                        init = {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
                            "protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "dump", "version": "0"}}}
                        r = await c.post(path, json=init, headers=h)
                        log.write(f"### {label} initialize\n".encode() + r.content + b"\n")
                        h["mcp-session-id"] = r.headers["mcp-session-id"]
                        await c.post(path, json={"jsonrpc": "2.0", "method": "notifications/initialized"}, headers=h)
                        if label == "instr":
                            continue
                        for i, (name, args) in enumerate(CALLS):
                            body = {"jsonrpc": "2.0", "id": 10 + i, "method": "tools/call", "params": {"name": name, "arguments": args}}
                            r = await c.post(path, json=body, headers=h)
                            log.write(f"### {label} {name} {args!r} -> {r.status_code}\n".encode() + r.content + b"\n")
                    # no-accept + GET probe + auth-less checks
                    r = await c.get("/mcp/")
                    log.write(f"### GET probe -> {r.status_code} {dict(r.headers)}\n".encode() + r.content + b"\n")
                    r = await c.post("/mcp/b1/", json={"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, headers={"content-type": "application/json"})
                    log.write(f"### POST no-session no-accept -> {r.status_code} {dict(r.headers)}\n".encode() + r.content + b"\n")
                    r = await c.post("/mcp", json={"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
                        "protocolVersion": "2099-01-01", "capabilities": {}, "clientInfo": {"name": "d", "version": "0"}}}, headers={"content-type": "application/json"})
                    log.write(f"### POST /mcp no slash, unknown protocol -> {r.status_code} {dict(r.headers)}\n".encode() + r.content + b"\n")


asyncio.run(main())
