"""binding.* oracle functions (internal/httpapi/binding, plan P1.17)."""

import asyncio
import base64
import json
import types
import urllib.parse

from oracle_fns import _arg, fn

_STATE = {}


def _jsonable(v):
    from fastapi.encoders import jsonable_encoder
    from pydantic import BaseModel

    if isinstance(v, BaseModel):
        return {
            "model": type(v).__name__,
            "fields_set": sorted(v.model_fields_set),
            "dump": jsonable_encoder(v.model_dump(mode="json")),
        }
    if hasattr(v, "filename") and hasattr(v, "file"):
        return {"upload": v.filename}
    return jsonable_encoder(v)


def _reached(route, names):
    async def endpoint(**values):
        from starlette.responses import Response

        body = {"route": route, "values": {k: _jsonable(v) for k, v in sorted(values.items()) if k in names}}
        return Response(json.dumps(body), status_code=299, headers={"x-oracle-reached": "1"})

    return endpoint


def _param_names(d):
    return {p.name for p in d.path_params + d.query_params + d.header_params + d.cookie_params + d.body_params}


def _binding_app():
    """The reference app (stub engine) with every route's endpoint swapped for one that answers 299
    with the values FastAPI bound; routing, the route class, dependencies, validation and the
    exception handlers stay the reference's own. No alias resolver or knowledge-bank check."""
    if "app" in _STATE:
        return _STATE["app"], _STATE["loop"]
    import fastapi.routing as fr

    from hindsight_api.api.http import create_app

    app = create_app(types.SimpleNamespace(audit_logger=None))
    app.state.resolve_bank_alias = None
    app.state.refuse_knowledge_bank = None
    for index, ctx in enumerate(fr.iter_route_contexts(app.routes)):
        r = ctx.original_route
        if isinstance(r, fr.APIRoute):
            r.dependant.call = _reached(index, _param_names(r.dependant))
    _STATE["app"], _STATE["loop"] = app, asyncio.new_event_loop()
    return _STATE["app"], _STATE["loop"]


@fn("binding.request")
def _request(a):
    """One request through the reference app: method, decoded path, raw query string, headers
    ([name, value] pairs) and body (text, or base64 in body_b64). Answers status, the headers that
    the comparison reads, and the body text (299 = the endpoint was reached, body = bound values)."""
    method, path = _arg(a, "method", str), _arg(a, "path", str)
    query = _arg(a, "query", str, "")
    headers = _arg(a, "headers", list, []) or []
    if "body_b64" in a:
        body = base64.b64decode(_arg(a, "body_b64", str))
    else:
        body = _arg(a, "body", str, "").encode("utf-8", "surrogatepass")
    app, loop = _binding_app()
    raw_headers = [(b"host", b"testserver")]
    for h in headers:
        raw_headers.append((h[0].lower().encode("latin-1"), h[1].encode("latin-1")))
    scope = {
        "type": "http",
        "asgi": {"version": "3.0", "spec_version": "2.4"},
        "http_version": "1.1",
        "method": method,
        "scheme": "http",
        "path": path,
        "raw_path": urllib.parse.quote(path).encode("ascii"),
        "root_path": "",
        "query_string": query.encode("latin-1"),
        "headers": raw_headers,
        "server": ("127.0.0.1", 8888),
        "client": ("127.0.0.1", 50000),
        "state": {},
    }
    sent = {"done": False}

    async def receive():
        if not sent["done"]:
            sent["done"] = True
            return {"type": "http.request", "body": body, "more_body": False}
        await asyncio.Future()

    out = {"status": None, "headers": {}, "body": b""}

    async def send(message):
        if message["type"] == "http.response.start":
            out["status"] = message["status"]
            for k, v in message.get("headers", []):
                out["headers"][k.decode("latin-1").lower()] = v.decode("latin-1")
        elif message["type"] == "http.response.body":
            out["body"] += message.get("body", b"")

    try:
        loop.run_until_complete(app(scope, receive, send))
    except Exception as e:  # noqa: BLE001
        # ServerErrorMiddleware has already sent its plain 500 when it re-raises.
        if out["status"] is None:
            out["status"], out["body"] = 500, f"{type(e).__name__}".encode()
    keep = ("content-type", "x-ignored-params", "x-oracle-reached")
    return {
        "status": out["status"],
        "headers": {k: v for k, v in sorted(out["headers"].items()) if k in keep},
        "body": out["body"].decode("utf-8", "replace"),
    }


def seeds():
    out = []
    for method, path, query, body in (
        ("GET", "/v1/default/banks/b/memories/list", "limit=5&tags=a&tags=b", ""),
        ("GET", "/v1/default/banks/b/memories/list", "limit=x&offset=-1", ""),
        ("PUT", "/v1/default/banks/b", "", '{"disposition_skepticism": "9", "x": 1}'),
        ("PUT", "/v1/default/banks/b", "", '{"name": '),
        ("PATCH", "/v1/default/banks/b/aliases/a", "", "[]"),
    ):
        args = {"method": method, "path": path, "query": query, "body": body}
        if body:
            args["headers"] = [["content-type", "application/json"]]
        out.append(("binding.request", args, "ok"))
    return out
