"""What the scripted servers of embeddings.tei_remote and recall.rerank_remote need for hosted providers.

redirect sends every request for another host to the scripted server, which records the host as "origin". In env,
"{url}" is the scripted server, "{service_account}" a service account file whose token_uri is the scripted server and
"{adc}" an authorized_user file; GOOGLE_* and CO_API_URL stay in the process environment, where the SDKs look for
them. The scripted token endpoint answers "stub-token". Errors of the cohere and google-genai SDKs become
["HTTP", status], those of an answer in another shape ["malformed", ""]: neither text is the port's.
"""

import base64
import functools
import inspect
import json
import os
import socket
import tempfile
from urllib.parse import parse_qs

from aiohttp import web

TOKEN_PATH = "/oauth2/token"
_ORIGIN = "x-scripted-origin"
_MALFORMED = ("ValidationError", "KeyError", "TypeError", "AttributeError", "IndexError", "JSONDecodeError", "UnknownApiResponseError")
_SDK = ("cohere", "google", "httpx", "httpcore")


def _key_files(url, folder):
    from cryptography.hazmat.primitives import serialization
    from cryptography.hazmat.primitives.asymmetric import rsa

    key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    pem = key.private_bytes(
        serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()
    ).decode()
    files = {
        "service_account": {
            "type": "service_account",
            "project_id": "file-project",
            "private_key_id": "k1",
            "private_key": pem,
            "client_email": "svc@example.test",
            "token_uri": url + TOKEN_PATH,
            "quota_project_id": "quota-project",
        },
        "adc": {
            "type": "authorized_user",
            "client_id": "id",
            "client_secret": "stub",
            "refresh_token": "stub",
            "quota_project_id": "quota-project",
        },
    }
    paths = {}
    for name, content in files.items():
        paths[name] = os.path.join(folder, name + ".json")
        with open(paths[name], "w") as f:
            json.dump(content, f)
    return paths


def _only_loopback(getaddrinfo):
    """No request may leave this machine: a host the redirect missed fails to resolve."""

    def lookup(host, *args, **kw):
        name = host.decode() if isinstance(host, bytes) else host
        if name not in (None, "", "localhost", "127.0.0.1", "::1"):
            raise socket.gaierror(f"scripted servers only, not {name}")
        return getaddrinfo(host, *args, **kw)

    return lookup


def redirect(env, url):
    import aiohttp
    import cohere
    import httpx
    import httpx2
    import requests

    env = {k: v.replace("{url}", url) for k, v in env.items()}
    folder = tempfile.TemporaryDirectory()
    if any("{service_account}" in v or "{adc}" in v for v in env.values()):
        for name, path in _key_files(url, folder.name).items():
            env = {k: v.replace("{%s}" % name, path) for k, v in env.items()}
    saved_env = dict(os.environ)
    os.environ.update({k: v for k, v in env.items() if k.startswith("GOOGLE_") or k == "CO_API_URL"})
    saved = [
        (aiohttp.ClientSession, "_request"),
        (httpx.AsyncHTTPTransport, "handle_async_request"),
        (httpx2.AsyncHTTPTransport, "handle_async_request"),
        (requests.Session, "request"),
        (socket, "getaddrinfo"),
        (cohere.AsyncClient, "__init__"),
    ]
    saved = [(o, n, getattr(o, n)) for o, n in saved]
    aio, hx, hx2, rq, lookup, co = (v for _, _, v in saved)
    socket.getaddrinfo = _only_loopback(lookup)

    def moved(target):
        host, _, path = target.partition("://")[2].partition("/")
        return (url + "/" + path, target[: -len(path) - 1]) if not target.startswith(url) else (target, None)

    async def aio_request(self, method, target, **kw):
        target, origin = moved(str(target))
        if origin:
            kw["headers"] = dict(kw.get("headers") or {}) | {_ORIGIN: origin}
        return await aio(self, method, target, **kw)

    def httpx_request(lib, send):
        async def handle(self, request):
            target, origin = moved(str(request.url))
            if origin:
                request.headers[_ORIGIN] = origin
                request.url = lib.URL(target)
            return await send(self, request)

        return handle

    def requests_request(self, method, target, **kw):
        if "googleapis.com/token" in target:
            target = url + TOKEN_PATH
        return rq(self, method, target, **kw)

    aiohttp.ClientSession._request = aio_request
    httpx.AsyncHTTPTransport.handle_async_request = httpx_request(httpx, hx)
    httpx2.AsyncHTTPTransport.handle_async_request = httpx_request(httpx2, hx2)
    requests.Session.request = requests_request

    if "max_retries" in inspect.signature(co).parameters:
        # cohere 7 retries by itself, below Hindsight's own retries; the image's 5.x does not.
        cohere.AsyncClient.__init__ = functools.partialmethod(co, max_retries=0)

    def undo():
        for o, n, v in saved:
            setattr(o, n, v)
        os.environ.clear()
        os.environ.update(saved_env)
        folder.cleanup()

    return env, undo


def origin(request):
    out = {"query": request.query_string} if request.query_string else {}
    if _ORIGIN in request.headers:
        out["origin"] = request.headers[_ORIGIN]
    return out


async def token(request, tokens):
    form = {k: v[0] for k, v in parse_qs((await request.read()).decode()).items()}
    got = {"grant_type": form["grant_type"]}
    if "assertion" in form:
        part = form["assertion"].split(".")[1]
        claims = json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4)))
        got |= {"iss": claims["iss"], "scope": claims["scope"]}
    tokens.append(got)
    return web.json_response({"access_token": "stub-token", "expires_in": 3600, "token_type": "Bearer"})


def _foreign(e):
    while e is not None:
        if type(e).__name__ in _MALFORMED or "invalid base64" in str(e) or getattr(e, "status_code", None) == 200:
            return ["malformed", ""]
        if type(e).__module__.split(".")[0] in _SDK:
            status = getattr(e, "status_code", None) or getattr(e, "code", None)
            return ["HTTP", str(status) if isinstance(status, int) else "transport"]
        e = e.__cause__
    return None


def error_class(e):
    return (_foreign(e) or [type(e).__name__])[0]


def error(e, url):
    return _foreign(e) or [type(e).__name__, str(e).replace(url, "{url}")]
