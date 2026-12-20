"""pyjson.loads and pyjson.jiter_error oracle functions (internal/pyjson, plan P1.6); pyjson.dumps lives in
oracle_fns.py."""

import json

from oracle_fns import OracleArgError, _arg, fn


@fn("pyjson.loads")
def _loads(a):
    """json.loads of "text" (str) or "hex" (bytes), re-encoded so lone surrogates cross the protocol:
    "ascii" = json.dumps(v), "raw_hex" = json.dumps(v, ensure_ascii=False) as surrogatepass UTF-8."""
    text, hexed = _arg(a, "text", str, None), _arg(a, "hex", str, None)
    if (text is None) == (hexed is None):
        raise OracleArgError("exactly one of text, hex")
    v = json.loads(text if text is not None else bytes.fromhex(hexed))
    raw = json.dumps(v, ensure_ascii=False).encode("utf-8", "surrogatepass")
    return {"ascii": json.dumps(v), "raw_hex": raw.hex()}


@fn("pyjson.jiter_error")
def _jiter_error(a):
    """The json_invalid error pydantic's validate_json gives for "text" (ctx["error"]), "" when it parses."""
    from typing import Any

    from pydantic import TypeAdapter, ValidationError

    try:
        TypeAdapter(Any).validate_json(_arg(a, "text", str))
    except ValidationError as e:
        return {"error": e.errors(include_url=False)[0]["ctx"]["error"]}
    return {"error": ""}


def seeds():
    out = []
    for text in ('{"b": 1, "a": [1.5, -0, 1E400, NaN], "b": "\\ud800\\udc00\\ud800"}', "-Infinity", ' "\\u2028" '):
        out.append(("pyjson.loads", {"text": text}, "ok"))
    for h in ("22eda08022", "fffe31003200", "efbbbf5b5d", "00000031", "2200000000d8000022000000"):
        out.append(("pyjson.loads", {"hex": h}, "ok"))
    for text in ("[1,]", '"\\ud800\\u12"', "\ufeff1", "01"):
        out.append(("pyjson.loads", {"text": text}, "JSONDecodeError"))
    out.append(("pyjson.loads", {"hex": "22eda022"}, "UnicodeDecodeError"))
    out.append(("pyjson.loads", {"text": "1" * 4301}, "ValueError"))
    out.append(("pyjson.loads", {}, "OracleArgError"))
    for text in ('{"semantic": 0.5}', "abc", "5.", '{"a":1,}', '"\\ud83d\\de00"', "[" * 201 + "1" + "]" * 201):
        out.append(("pyjson.jiter_error", {"text": text}, "ok"))
    out.append(("pyjson.jiter_error", {}, "OracleArgError"))
    return out
