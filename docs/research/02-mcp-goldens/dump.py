"""Dump the MCP tools/list + initialize of Hindsight's three HTTP MCP servers (raw wire bytes)."""
import asyncio
import json
import os
import sys
from unittest.mock import MagicMock

OUT = sys.argv[1]
os.makedirs(OUT, exist_ok=True)

from hindsight_api.api import mcp as mcp_mod  # noqa: E402


def make_memory():
    m = MagicMock()
    m._operation_validator = None

    async def _cfg(bank_id, ctx):
        return {}

    m._config_resolver.get_bank_config = _cfg

    async def _alias(bank_id, request_context=None):
        return bank_id

    m.resolve_bank_alias = _alias

    async def _auth(ctx):
        return None

    m._tenant_extension.authenticate_mcp = _auth
    return m


async def main():
    import httpx
    from fastapi import FastAPI

    memory = make_memory()
    servers = mcp_mod.create_mcp_servers(memory)
    inner = FastAPI()
    app = mcp_mod.MCPMiddleware(
        inner,
        memory=memory,
        prefix="/mcp",
        multi_bank_app=servers.multi_bank_app,
        single_bank_app=servers.single_bank_app,
        multi_bank_server=servers.multi_bank_server,
        single_bank_server=servers.single_bank_server,
        knowledge_bank_app=servers.knowledge_bank_app,
        knowledge_bank_server=servers.knowledge_bank_server,
    )
    async with servers.multi_bank_app.router.lifespan_context(servers.multi_bank_app):
        async with servers.single_bank_app.router.lifespan_context(servers.single_bank_app):
            async with servers.knowledge_bank_app.router.lifespan_context(servers.knowledge_bank_app):
                transport = httpx.ASGITransport(app=app)
                async with httpx.AsyncClient(transport=transport, base_url="http://t") as c:
                    for label, path in (("multi", "/mcp/"), ("single", "/mcp/b1/"), ("kb", "/mcp/kb/k1/")):
                        h = {"accept": "application/json, text/event-stream", "content-type": "application/json"}
                        init = {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
                            "protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "dump", "version": "0"}}}
                        r = await c.post(path, json=init, headers=h)
                        open(f"{OUT}/{label}-initialize.raw", "wb").write(
                            (str(r.status_code) + "\n" + "\n".join(f"{k}: {v}" for k, v in r.headers.items()) + "\n\n").encode() + r.content)
                        sid = r.headers.get("mcp-session-id")
                        if sid:
                            h["mcp-session-id"] = sid
                        await c.post(path, json={"jsonrpc": "2.0", "method": "notifications/initialized"}, headers=h)
                        r = await c.post(path, json={"jsonrpc": "2.0", "id": 2, "method": "tools/list"}, headers=h)
                        open(f"{OUT}/{label}-tools-list.raw", "wb").write(
                            (str(r.status_code) + "\n" + "\n".join(f"{k}: {v}" for k, v in r.headers.items()) + "\n\n").encode() + r.content)


asyncio.run(main())
