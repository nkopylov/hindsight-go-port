"""MCP tool argument decoding for plan P5.24, on the production freeze (fastmcp 4.2.6).

mcpargs.validate runs a tools/call argument object through what the server does before the tool body:
the tolerant wrapper of api/mcp.py (unknown keys dropped, JSON strings parsed for array/object
parameters, with the module's own helpers) and then FastMCP's argument validation (the cached
TypeAdapter of a callable with the tool function's signature, lax mode). It returns the bound keyword
arguments in signature order, or the refusal.

mcpargs.build_content_dict, mcpargs.parse_timestamp and mcpargs.validate_mm_inputs are the handler-side
checks of mcp_tools.py.
"""

import contextlib
import enum
import inspect
import math
import os
import sys
import typing
from functools import lru_cache

from oracle_fns import OracleArgError, _arg, _f64_bits, _hs, fn


@lru_cache(maxsize=None)
def _tools(mode):
    os.environ.setdefault("HINDSIGHT_API_ENABLE_KB", "false")
    with contextlib.redirect_stdout(sys.stderr):
        from unittest.mock import MagicMock

        mcp = _hs("api.mcp")
        server = mcp.create_mcp_server(MagicMock(), multi_bank=(mode == "multi"))
        return mcp._get_mcp_tools(server)


@lru_cache(maxsize=None)
def _adapter(mode, name):
    from fastmcp.tools import function_tool
    from fastmcp.utilities.types import get_cached_typeadapter

    tool = _tools(mode)[name]
    sig = inspect.signature(tool.fn)

    def capture(*args, **kwargs):
        bound = sig.bind(*args, **kwargs)
        bound.apply_defaults()
        return dict(bound.arguments)

    capture.__signature__ = sig
    capture.__annotations__ = typing.get_type_hints(tool.fn, include_extras=True)
    capture.__name__ = tool.fn.__name__
    capture.__qualname__ = tool.fn.__qualname__
    capture.__module__ = tool.fn.__module__
    return tool, get_cached_typeadapter(function_tool._wrap_body_errors(capture))


def _tolerant(tool, arguments):
    mcp = _hs("api.mcp")
    properties = tool.parameters.get("properties", {})
    allowed = set(properties)
    arrays, objects = set(), set()
    for param_name, param_schema in properties.items():
        mcp._collect_coercible_types(param_schema, param_name, arrays, objects)
    if set(arguments) - allowed:
        arguments = {k: v for k, v in arguments.items() if k in allowed}
    return mcp._coerce_string_json(arguments, arrays, objects)


def _norm(v):
    if v is None or isinstance(v, (bool, int, str)):
        return v
    if isinstance(v, float):
        return v if math.isfinite(v) else {"$f64": _f64_bits(v)}
    if isinstance(v, enum.Enum):
        return v.value
    if isinstance(v, list):
        return [_norm(x) for x in v]
    if isinstance(v, dict):
        return {k: _norm(x) for k, x in v.items()}
    if hasattr(v, "model_fields_set"):
        fields = list(type(v).model_fields)
        return {
            "$model": type(v).__name__,
            "set": [f for f in fields if f in v.model_fields_set],
            "data": {f: _norm(getattr(v, f)) for f in fields},
        }
    if hasattr(v, "isoformat"):
        return {"$dt": v.isoformat()}
    raise OracleArgError(f"cannot normalise {type(v).__name__}")


@fn("mcpargs.validate")
def _validate(a):
    from fastmcp.tools import function_tool

    mode = _arg(a, "mode", str)
    tool, adapter = _adapter(mode, _arg(a, "tool", str))
    arguments = _arg(a, "arguments", dict)
    try:
        kwargs = function_tool._validate_input(adapter, _tolerant(tool, arguments), strict=None)
    except Exception as e:
        errors = e.errors() if hasattr(e, "errors") else []
        return {"accepted": False, "class": type(e).__name__, "types": [err["type"] for err in errors]}
    return {"accepted": True, "kwargs": _norm(kwargs)}


@fn("mcpargs.build_content_dict")
def _build_content_dict(a):
    d, err = _hs("mcp_tools").build_content_dict(
        content=_arg(a, "content", str),
        context=_arg(a, "context", str),
        timestamp=a.get("timestamp"),
        tags=a.get("tags"),
        metadata=a.get("metadata"),
        document_id=a.get("document_id"),
        strategy=a.get("strategy"),
        update_mode=a.get("update_mode"),
    )
    return {"dict": _norm(d), "error": err}


@fn("mcpargs.parse_timestamp")
def _parse_timestamp(a):
    return _norm(_hs("mcp_tools").parse_timestamp(_arg(a, "timestamp", str)))


@fn("mcpargs.validate_mm_inputs")
def _validate_mm_inputs(a):
    return _hs("mcp_tools")._validate_mental_model_inputs(
        name=a.get("name"), source_query=a.get("source_query"), max_tokens=a.get("max_tokens"), tags_match=a.get("tags_match")
    )


def seeds():
    return [
        ("mcpargs.validate", {"mode": "multi", "tool": "list_tags", "arguments": {"limit": "5000", "explanation": "x"}}, "ok"),
        ("mcpargs.validate", {"mode": "single", "tool": "retain", "arguments": {"content": "c", "tags": '["a","b"]', "bank_id": "b"}}, "ok"),
        ("mcpargs.validate", {"mode": "multi", "tool": "create_mental_model",
                              "arguments": {"name": "n", "source_query": "q", "trigger": {"refresh_cron": " 0 3 * * * ", "budget": "low"}}}, "ok"),
        ("mcpargs.build_content_dict", {"content": "c", "context": "general", "timestamp": "2024-W03-1"}, "ok"),
        ("mcpargs.parse_timestamp", {"timestamp": "20240115T1030Z"}, "ok"),
        ("mcpargs.validate_mm_inputs", {"name": " ", "max_tokens": 9000}, "ok"),
    ]
