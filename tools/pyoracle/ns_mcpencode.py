"""MCP tool result encoders for plan P5.26, on the production freeze (fastmcp 4.2.6, pydantic 2.14).

A value travels as JSON with tagged leaves: {"$dt": "<isoformat>"} is a datetime, {"$uuid": "<hex>"}
a uuid.UUID, {"$f": "<16 hex digits>"} a float with exact bits. Every function returns {"ok": text}
or {"error": [class, str(e)]}.

mcpencode.text            json.dumps(value, indent=2 or None, default=str) — the bank-id tools' _run_tool
mcpencode.structured      what FastMCP 4.2.6 sends for a dict-returning tool: the text content and the
                          structuredContent object (equal bytes), or the error it raises
mcpencode.model_json      RecallResult.model_dump_json(): pydantic's compact JSON of the dumped value
mcpencode.reflect_text    json.dumps(json.loads(model_dump_json(indent=2)), indent=2) — bank-id reflect
"""

import datetime as _dt
import json
import uuid

from oracle_fns import OracleArgError, _arg, _float, fn


def _value(v):
    if isinstance(v, dict):
        if len(v) == 1:
            (k, x), = v.items()
            if k == "$dt":
                return _dt.datetime.fromisoformat(x)
            if k == "$uuid":
                return uuid.UUID(x)
            if k == "$f":
                return _float({"f64": x})
        return {k: _value(x) for k, x in v.items()}
    if isinstance(v, list):
        return [_value(x) for x in v]
    return v


def _wrap(f):
    try:
        return {"ok": f()}
    except Exception as e:  # noqa: BLE001 - the class and text are what the oracle compares
        return {"error": [type(e).__name__, str(e)]}


def _any_adapter():
    from pydantic import TypeAdapter

    return TypeAdapter(object)


@fn("mcpencode.text")
def _text(a):
    v = _value(_arg(a, "value"))
    indent = 2 if _arg(a, "indent", bool) else None
    return _wrap(lambda: json.dumps(v, indent=indent, default=str))


@fn("mcpencode.structured")
def _structured(a):
    from fastmcp.tools import base

    v = _value(_arg(a, "value"))
    if not isinstance(v, dict):
        raise OracleArgError("value must be an object")

    def run():
        structured = base._serialize_to_jsonable(v, dict)
        text = base.default_serializer(structured)
        wire = _any_adapter().dump_json(structured).decode()
        if wire != text:
            raise AssertionError(f"structuredContent {wire!r} differs from text {text!r}")
        return text

    return _wrap(run)


@fn("mcpencode.model_json")
def _model_json(a):
    v = _value(_arg(a, "value"))
    return _wrap(lambda: _any_adapter().dump_json(v).decode())


@fn("mcpencode.reflect_text")
def _reflect_text(a):
    v = _value(_arg(a, "value"))
    return _wrap(lambda: json.dumps(json.loads(_any_adapter().dump_json(v, indent=2)), indent=2))


def seeds():
    value = {
        "bank_id": "b",
        "when": {"$dt": "2026-01-02T03:04:05.120000+00:00"},
        "id": {"$uuid": "6f9619ff-8b86-d011-b42d-00c04fc964ff"},
        "score": {"$f": "3fe0000000000000"},
        "results": [{"text": "Grüße", "tags": ["a", None, True]}],
    }
    nan = {"x": {"$f": "7ff8000000000000"}}
    out = [("mcpencode.text", {"value": value, "indent": i}, "ok") for i in (True, False)]
    out.append(("mcpencode.text", {"value": [1, "x"], "indent": False}, "ok"))
    for f in ("mcpencode.structured", "mcpencode.model_json", "mcpencode.reflect_text"):
        out.append((f, {"value": value}, "ok"))
        out.append((f, {"value": nan}, "ok"))
    out.append(("mcpencode.structured", {"value": [1]}, "OracleArgError"))
    return out
