"""routing.* oracle functions (internal/httpapi/router, plan P1.16)."""

import asyncio
import json
import types
import urllib.parse

from oracle_fns import _arg, fn


@fn("routing.compile_path")
def _compile_path(a):
    from starlette.routing import compile_path

    regex, fmt, convertors = compile_path(_arg(a, "path", str))
    return {"regex": regex.pattern, "format": fmt, "convertors": {k: type(v).__name__ for k, v in convertors.items()}}


_STATE = {}


def _fake_endpoint(index):
    async def endpoint(scope, receive, send):
        body = json.dumps({"route": index, "params": dict(scope.get("path_params", {}))}).encode()
        await send({"type": "http.response.start", "status": 200, "headers": [(b"x-oracle-route", b"1")]})
        await send({"type": "http.response.body", "body": body})

    return endpoint


def _routing_app():
    """The reference app (stub engine) with every endpoint swapped for one that reports its route
    index (the flattened order of tools/routesgen) and path params; routing, 404/405/307 and the
    exception handlers stay the reference's own."""
    if "app" in _STATE:
        return _STATE["app"], _STATE["loop"]
    import fastapi.routing as fr

    from hindsight_api.api.http import create_app

    app = create_app(types.SimpleNamespace(audit_logger=None))
    index = 0
    for route in app.routes:
        if hasattr(route, "path_format"):
            route.app = _fake_endpoint(index)
            index += 1
            continue
        route.effective_candidates()
        for ctx in route.effective_route_contexts():
            ctx.app = _fake_endpoint(index)
            index += 1
    if index != len(list(fr.iter_route_contexts(app.routes))):
        raise RuntimeError("route flattening disagrees with iter_route_contexts")
    _STATE["app"], _STATE["loop"] = app, asyncio.new_event_loop()
    return _STATE["app"], _STATE["loop"]


@fn("routing.proxy_headers")
def _proxy_headers(a):
    """uvicorn's ProxyHeadersMiddleware: the client and the scheme the application sees."""
    from uvicorn.middleware.proxy_headers import ProxyHeadersMiddleware

    seen = {}

    async def app(scope, receive, send):
        seen.update(client=list(scope["client"]), scheme=scope["scheme"])

    headers = [(k.lower().encode(), v.encode()) for k, v in _arg(a, "headers", list)]
    scope = {"type": "http", "client": (_arg(a, "peer", str), 5000), "scheme": "http", "headers": headers}
    asyncio.run(ProxyHeadersMiddleware(app, _arg(a, "allow", str))(scope, None, None))
    return seen


@fn("routing.match")
def _match(a):
    """One request through the reference router: method, raw (still percent-encoded, ASCII) path,
    root_path (HINDSIGHT_API_BASE_PATH) and Host header; the path is decoded as uvicorn's httptools
    protocol does."""
    method, raw = _arg(a, "method", str), _arg(a, "raw_path", str)
    root, host = _arg(a, "root_path", str, ""), _arg(a, "host", str, "testserver")
    app, loop = _routing_app()
    app.root_path = root
    path = urllib.parse.unquote(raw) if "%" in raw else raw
    scope = {
        "type": "http",
        "asgi": {"version": "3.0", "spec_version": "2.4"},
        "http_version": "1.1",
        "method": method,
        "scheme": _arg(a, "scheme", str, "http"),
        "path": path,
        "raw_path": raw.encode("ascii"),
        "root_path": "",
        "query_string": b"",
        "headers": [(b"host", host.encode("latin-1"))],
        "server": ("127.0.0.1", 8888),
        "client": ("127.0.0.1", 50000),
        "state": {},
    }
    sent = {"done": False}

    async def receive():
        if not sent["done"]:
            sent["done"] = True
            return {"type": "http.request", "body": b"", "more_body": False}
        await asyncio.Future()

    out = {"status": None, "headers": {}, "body": b""}

    async def send(message):
        if message["type"] == "http.response.start":
            out["status"] = message["status"]
            for k, v in message.get("headers", []):
                out["headers"][k.decode("latin-1").lower()] = v.decode("latin-1")
        elif message["type"] == "http.response.body":
            out["body"] += message.get("body", b"")

    loop.run_until_complete(app(scope, receive, send))
    res = {
        "status": out["status"],
        "path": path,
        "route": None,
        "params": None,
        "allow": out["headers"].get("allow"),
        "location": out["headers"].get("location"),
        "body": None,
    }
    if "x-oracle-route" in out["headers"]:
        got = json.loads(out["body"])
        res["route"], res["params"] = got["route"], got["params"]
    else:
        res["body"] = out["body"].decode("utf-8")
    return res


def seeds():
    out = []
    for path in ("/health", "/v1/default/banks/{bank_id}", "/v1/default/files/download/{key:path}", "/x/{n:int}/{f:float}/{u:uuid}"):
        out.append(("routing.compile_path", {"path": path}, "ok"))
    out.append(("routing.compile_path", {"path": "/x/{a}/{a}"}, "ValueError"))
    for method, raw, root in (
        ("GET", "/health", ""),
        ("POST", "/health", ""),
        ("GET", "/health/", ""),
        ("GET", "/v1/default/banks/b/documents/a/b/chunks", ""),
        ("GET", "/v1/default/banks/b%2Fc", ""),
        ("GET", "/hs/health", "/hs"),
        ("GET", "/nope", ""),
    ):
        out.append(("routing.match", {"method": method, "raw_path": raw, "root_path": root}, "ok"))
    return out
