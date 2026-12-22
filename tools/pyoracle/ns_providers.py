"""providers.* oracle functions for internal/llm/providers.

providers.call builds the LLM of an environment with the real LLMProvider.from_env and runs .call,
.call_with_tools or .verify_connection over the provider's own HTTP client against a scripted server on
loopback; "{url}" in the environment is the server's address and "{dir}" the folder of the call's "files", where
"{private_key}" is a new RSA key. /token and the metadata server's token path answer with "tokens", one after the
other. Each other request takes the next scripted reply (a
body with any status and headers, a dropped connection, or no answer). Backoff sleeps are recorded instead of
slept, random draws are pinned to 0.5 and the clock that reads rate-limit resets is fixed. The per-attempt
deadline passes when the server reaches a reply scripted to hang.
"""

import asyncio
import base64
import http
import json
import os
import pathlib
import re
import socket
import tempfile
import types
import urllib.parse
from datetime import UTC, datetime

from ns_gemini import _Module, _patched, _record, response_format
from oracle_fns import OracleArgError, _arg, _hs, fn

_NOW = datetime(2026, 12, 7, 12, 0, 0, tzinfo=UTC)

# Headers of the HTTP client; a user agent counts when Hindsight sets it.
_NOISE = re.compile(r"(host|connection|accept|accept-encoding|content-length|x-stainless-.*|x-goog-api-client): .*|user-agent: (?!hindsight/).*")


class _FixedDT(datetime):
    @classmethod
    def now(cls, tz=None):
        return _NOW if tz is not None else _NOW.replace(tzinfo=None)


def _private_key():
    from cryptography.hazmat.primitives import serialization as s
    from cryptography.hazmat.primitives.asymmetric import rsa

    key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    return key.private_bytes(s.Encoding.PEM, s.PrivateFormat.PKCS8, s.NoEncryption()).decode()


def _jwt_claims(token):
    head, claims, _ = token.split(".")
    head, claims = (json.loads(base64.urlsafe_b64decode(p + "==")) for p in (head, claims))
    claims["exp"] -= claims.pop("iat")
    return {"alg": head["alg"], "kid": head.get("kid"), **{k: claims[k] for k in sorted(claims)}}


class _Server:
    def __init__(self, replies, tokens):
        self.replies, self.requests = replies, []
        self.tokens, self.token_requests = tokens, []
        self.hung = asyncio.Event()

    def token(self, path, body):
        """The reply of a token endpoint or the metadata server, None for any other path."""
        if path == "/token":
            form = {k: v[0] for k, v in sorted(urllib.parse.parse_qs(body.decode()).items())}
            if "assertion" in form:
                form["assertion"] = _jwt_claims(form["assertion"])
            self.token_requests.append(form)
        elif path.startswith("/computeMetadata/v1/instance/service-accounts/default/token"):
            self.token_requests.append({"metadata": urllib.parse.unquote(path.partition("?")[2])})
        elif path.startswith("/computeMetadata/v1/project/"):
            return "metadata-project"
        elif path.startswith("/computeMetadata") or path == "/":
            return {"email": "default", "scopes": []}
        else:
            return None
        return self.tokens[min(len(self.token_requests), len(self.tokens)) - 1]

    async def handle(self, reader, writer):
        try:
            while True:
                head = (await reader.readuntil(b"\r\n\r\n")).decode("latin-1").split("\r\n")
                headers = {k.lower(): v.strip() for k, _, v in (line.partition(":") for line in head[1:] if line)}
                body = await reader.readexactly(int(headers.get("content-length", "0")))
                method, path, _ = head[0].split(" ")
                r = self.token(path, body)
                if r is not None:
                    self.reply(writer, r if "body" in r else {"body": r, "headers": {"Metadata-Flavor": "Google"}})
                    await writer.drain()
                    continue
                kept = {k: v for k, v in sorted(headers.items()) if not _NOISE.fullmatch(f"{k}: {v}")}
                if "x-amz-date" in kept:
                    kept["x-amz-date"] = "{date}"
                    kept["authorization"] = re.sub(r"/\d{8}/", "/{date}/", re.sub(r"[0-9a-f]{64}$", "{signature}", kept["authorization"]))
                self.requests.append({"method": method, "path": path, "headers": kept,
                                      "body": dict(sorted(json.loads(body).items()))})
                r = self.replies[min(len(self.requests), len(self.replies)) - 1]
                if r.get("fail") == "timeout":
                    self.hung.set()
                    await reader.read()
                    return
                if r.get("fail") == "disconnect":
                    return
                self.reply(writer, r)
                await writer.drain()
        except (ConnectionError, asyncio.IncompleteReadError):
            pass
        finally:
            writer.close()

    @staticmethod
    def reply(writer, r):
        status = r.get("status", 200)
        raw = r["body"] if isinstance(r.get("body"), str) else json.dumps(r.get("body", {}), ensure_ascii=False)
        data = raw.encode("utf-8")
        lines = {"Content-Type": "application/json", **r.get("headers", {}), "Content-Length": len(data)}
        writer.write(
            f"HTTP/1.1 {status} {http.HTTPStatus(status).phrase}\r\n".encode()
            + "".join(f"{k}: {v}\r\n" for k, v in lines.items()).encode()
            + b"\r\n"
            + data
        )


def _loopback_only(host, *args, **kw):
    if host not in ("127.0.0.1", "localhost"):
        raise socket.gaierror(f"no network in the oracle: {host}")
    return _getaddrinfo(host, *args, **kw)


_getaddrinfo = socket.getaddrinfo


async def _run(a, model):
    from google.auth import _exponential_backoff as token_backoff
    from google.genai import _api_client as gapi
    from google.oauth2 import credentials as user_credentials
    from google.oauth2 import service_account

    cfg_mod, lw, rr = _hs("config"), _hs("engine.llm_wrapper"), _hs("engine.remote_retry")
    tracing, trace, iface = _hs("tracing"), _hs("engine.llm_trace"), _hs("engine.llm_interface")
    ocl = _hs("engine.providers.openai_compatible_llm")
    impls = [ocl, _hs("engine.providers.openai_responses_llm"), _hs("engine.providers.gemini_llm"), _hs("engine.providers.litellm_llm")]
    if _arg(a, "env", dict).get("HINDSIGHT_API_LLM_PROVIDER") == "bedrock":
        os.environ["LITELLM_OFFLINE_MODE"] = "true"
        import litellm  # noqa: F401 - its price list is read on import and must be the packaged one
    replies = _arg(a, "replies", list)
    if not replies:
        raise OracleArgError("replies must not be empty")
    up = _Server(replies, _arg(a, "tokens", list, []))
    sleeps, records = [], []

    async def fake_sleep(d):
        sleeps.append(d)

    async def wait_for(coro, timeout):
        call, hung = asyncio.ensure_future(coro), asyncio.ensure_future(up.hung.wait())
        await asyncio.wait({call, hung}, return_when=asyncio.FIRST_COMPLETED)
        hung.cancel()
        if call.done():
            return call.result()
        up.hung.clear()
        call.cancel()
        await asyncio.gather(call, return_exceptions=True)
        raise TimeoutError

    half = types.SimpleNamespace(randint=lambda lo, hi: lo + (hi - lo + 1) // 2, uniform=lambda lo, hi: lo + (hi - lo) * 0.5)
    recorder = types.SimpleNamespace(record_llm_call=lambda **kw: records.append(_record(kw)))
    server = await asyncio.start_server(up.handle, "127.0.0.1", 0)
    url = f"http://127.0.0.1:{server.sockets[0].getsockname()[1]}"
    folder = tempfile.TemporaryDirectory()

    def fill(text):
        return text.replace("{url}", url).replace("{host}", url[7:]).replace("{dir}", folder.name)

    def hide(text):
        return text.replace(url, "{url}").replace(folder.name, "{dir}")

    for name, content in _arg(a, "files", dict, {}).items():
        content = {k: _private_key() if v == "{private_key}" else fill(v) for k, v in content.items()}
        pathlib.Path(folder.name, name).write_text(json.dumps(content))
    saved_env, saved_cache = dict(os.environ), cfg_mod._config_cache
    os.environ.clear()
    os.environ.update({k: fill(v) for k, v in _arg(a, "env", dict).items()}, LITELLM_OFFLINE_MODE="true")
    llm = None
    out = {"content": None, "usage": None, "error": None}
    try:
        with _patched(
            *[(m, "asyncio", _Module(asyncio, sleep=fake_sleep, wait_for=wait_for)) for m in impls],
            (gapi, "asyncio", _Module(asyncio, sleep=fake_sleep)),
            (gapi, "random", half),
            (token_backoff, "random", half),
            (token_backoff, "time", types.SimpleNamespace(sleep=sleeps.append)),
            (socket, "getaddrinfo", _loopback_only),
            (service_account, "_GOOGLE_OAUTH2_TOKEN_ENDPOINT", f"{url}/token"),
            (user_credentials, "_GOOGLE_OAUTH2_TOKEN_ENDPOINT", f"{url}/token"),
            (ocl, "datetime", _FixedDT),
            (rr, "random", half),
            (tracing, "get_span_recorder", lambda: recorder),
        ):
            try:
                cfg_mod._config_cache = cfg_mod.HindsightConfig.from_env()
                llm = lw.LLMProvider.from_env()
                retry = {
                    "max_retries": _arg(a, "max_retries", int, 2),
                    "initial_backoff": 1.0,
                    "max_backoff": float(_arg(a, "max_backoff", (int, float), 60.0)),
                }
                tools = _arg(a, "tools", dict, None)
                if tools is not None:
                    c = tools["tool_choice"]
                    res = await llm.call_with_tools(
                        messages=tools["messages"],
                        tools=tools["tools"],
                        max_completion_tokens=tools.get("max_completion_tokens"),
                        scope=tools["scope"],
                        tool_choice=iface.LLMToolChoice(
                            mode=iface.LLMToolChoiceMode(c["mode"]), function_name=c.get("function_name")
                        ),
                        declared_tools=tools.get("declared_tools"),
                        strict_schema=_arg(a, "strict", bool, True),
                        **retry,
                    )
                    result = res.model_dump(mode="json")
                    for call in result["tool_calls"]:
                        if call["id"].startswith("call_"):
                            call["id"] = call["id"][:-12] + "0" * 12
                    out["result"] = result
                elif _arg(a, "verify", bool, False):
                    await llm.verify_connection()
                else:
                    temp = _arg(a, "temperature", (int, float), None)
                    res = await llm.call(
                        messages=_arg(a, "messages", list),
                        response_format=model,
                        max_completion_tokens=_arg(a, "max_completion_tokens", int, None),
                        temperature=None if temp is None else float(temp),
                        scope=_arg(a, "scope", str, "memory"),
                        skip_validation=True,
                        strict_schema=_arg(a, "strict", bool, None),
                        **retry,
                    )
                    out["content"], out["usage"] = res.content, res.usage.model_dump()
            except Exception as e:  # noqa: BLE001 - the class and text are the result
                out["error"] = {
                    "class": type(e).__name__,
                    "message": hide(str(e)),
                    "transient": rr.is_transient_remote_error(e),
                    "status": rr.status_code_of(e),
                }
    finally:
        cfg_mod._config_cache = saved_cache
        os.environ.clear()
        os.environ.update(saved_env)
        if llm is not None:
            await llm.cleanup()
        server.close()
        folder.cleanup()
    if up.token_requests:
        out["token_requests"] = json.loads(hide(json.dumps(up.token_requests)))
    out.update(requests=json.loads(hide(json.dumps(up.requests))), sleeps=sleeps, records=records)
    return out


@fn("providers.call")
def _call(a):
    """LLMProvider.from_env() under exactly "env", then .call(messages, response_format=<the model "format" names>,
    ..., skip_validation=True); .call_with_tools(**tools) with "tools"; .verify_connection() with "verify". Returns
    the requests, the sleeps, the trace records, and the content and usage (or the tool turn's result) or the
    error's class, str(), status and transient verdict. A body's top-level keys are sorted."""
    return asyncio.run(_run(a, response_format(_arg(a, "format", dict, None))))


def seeds():
    env = {"HINDSIGHT_API_LLM_PROVIDER": "openai-responses", "HINDSIGHT_API_LLM_API_KEY": "k", "HINDSIGHT_API_LLM_BASE_URL": "{url}/v1"}
    base = {"env": env, "messages": [{"role": "user", "content": "hi"}]}
    ok = {"body": {"status": "completed", "output": [{"type": "message", "content": [{"type": "output_text", "text": "ok"}]}]}}
    return [
        ("providers.call", {**base, "replies": [ok]}, "ok"),
        ("providers.call", {**base, "replies": [{"status": 500, "body": "down"}, {"fail": "disconnect"}, ok]}, "ok"),
        ("providers.call", {**base, "replies": []}, "OracleArgError"),
    ]
