"""Function registry of the Python oracle (D2, plan P0.13).

Every entry takes the request's ``args`` object and returns a value that ``to_json`` can encode.
An exception propagates to the server, which reports ``type(e).__name__`` and ``str(e)``; a bad
request (missing or mistyped argument) raises ``OracleArgError`` so it is never confused with a
Python error of the function under test.
"""

import dataclasses
import datetime as _dt
import enum
import importlib
import json
import math
import os
import platform
import re
import struct
import sys
import time
import types
import uuid
from functools import lru_cache
from zoneinfo import ZoneInfo

import regex

REGISTRY = {}


class OracleArgError(Exception):
    pass


def fn(name):
    def deco(f):
        REGISTRY[name] = f
        return f

    return deco


_MISSING = object()


def _arg(a, key, kind=None, default=_MISSING):
    if not isinstance(a, dict):
        raise OracleArgError("args must be an object")
    if key not in a:
        if default is _MISSING:
            raise OracleArgError(f"missing argument {key!r}")
        return default
    v = a[key]
    if kind is not None and v is not None and not isinstance(v, kind):
        raise OracleArgError(f"argument {key!r} must be {kind}, got {type(v).__name__}")
    if kind is not None and v is None and default is _MISSING:
        raise OracleArgError(f"argument {key!r} must not be null")
    return v


def _hs(module):
    return importlib.import_module("hindsight_api." + module)


# ---- typed values -------------------------------------------------------------------------


def _float(v):
    """A float argument: a JSON number, or {"f64": "<16 hex digits>"} for exact bits incl. NaN/inf."""
    if isinstance(v, bool):
        raise OracleArgError("float argument is a bool")
    if isinstance(v, (int, float)):
        return float(v)
    if isinstance(v, dict) and isinstance(v.get("f64"), str):
        return struct.unpack(">d", bytes.fromhex(v["f64"]))[0]
    raise OracleArgError(f"bad float argument {v!r}")


def _f64_bits(x):
    return struct.pack(">d", x).hex()


def _tz(spec):
    """null → naive; "utc" → timezone.utc; "fixed:+08:00" → timezone(offset); "zone:<IANA>" → ZoneInfo."""
    if spec is None:
        return None
    if spec == "utc":
        return _dt.timezone.utc
    if isinstance(spec, str) and spec.startswith("fixed:"):
        m = re.fullmatch(r"([+-])(\d\d):(\d\d)(?::(\d\d))?", spec[6:])
        if not m:
            raise OracleArgError(f"bad fixed offset {spec!r}")
        sign = -1 if m.group(1) == "-" else 1
        delta = _dt.timedelta(hours=int(m.group(2)), minutes=int(m.group(3)), seconds=int(m.group(4) or 0))
        return _dt.timezone(sign * delta)
    if isinstance(spec, str) and spec.startswith("zone:"):
        return ZoneInfo(spec[5:])
    raise OracleArgError(f"bad tz spec {spec!r}")


def _datetime(v):
    """A datetime argument: an ISO string (parsed by datetime.fromisoformat) or components."""
    if isinstance(v, str):
        return _dt.datetime.fromisoformat(v)
    if not isinstance(v, dict):
        raise OracleArgError(f"bad datetime argument {v!r}")
    return _dt.datetime(
        _arg(v, "y", int),
        _arg(v, "mo", int, 1),
        _arg(v, "d", int, 1),
        _arg(v, "h", int, 0),
        _arg(v, "mi", int, 0),
        _arg(v, "s", int, 0),
        _arg(v, "us", int, 0),
        tzinfo=_tz(v.get("tz")),
        fold=_arg(v, "fold", int, 0),
    )


def _dt_out(d):
    off = d.utcoffset()
    return {
        "y": d.year,
        "mo": d.month,
        "d": d.day,
        "h": d.hour,
        "mi": d.minute,
        "s": d.second,
        "us": d.microsecond,
        "utcoffset_s": None if off is None else off.total_seconds(),
        "tzname": None if d.tzinfo is None else str(d.tzinfo),
        "iso": d.isoformat(),
    }


def _resolve_class(path):
    if not isinstance(path, str) or not path.startswith("hindsight_api."):
        raise OracleArgError(f"class outside hindsight_api: {path!r}")
    mod, _, name = path.rpartition(".")
    return getattr(importlib.import_module(mod), name)


def decode_tags(v):
    """Turn tagged JSON objects into Python values (render args, pyjson.dumps with tags=true).

    {"$datetime": <datetime arg>}, {"$date": "YYYY-MM-DD"}, {"$tz": <tz spec>}, {"$uuid": "..."},
    {"$f64": "<hex bits>"}, {"$tuple": [...]}, {"$ns": {...}} (SimpleNamespace),
    {"$obj": "hindsight_api.<module>.<Class>", "kwargs": {...}}, {"$enum": "hindsight_api....", "value": v}.
    """
    if isinstance(v, list):
        return [decode_tags(x) for x in v]
    if not isinstance(v, dict):
        return v
    if len(v) == 1:
        (k, x) = next(iter(v.items()))
        if k == "$datetime":
            return _datetime(x)
        if k == "$date":
            return _dt.date.fromisoformat(x)
        if k == "$tz":
            return _tz(x)
        if k == "$uuid":
            return uuid.UUID(x)
        if k == "$f64":
            return _float({"f64": x})
        if k == "$tuple":
            return tuple(decode_tags(i) for i in x)
        if k == "$ns":
            return types.SimpleNamespace(**{kk: decode_tags(vv) for kk, vv in x.items()})
    if "$obj" in v and set(v) <= {"$obj", "kwargs"}:
        return _resolve_class(v["$obj"])(**{k: decode_tags(x) for k, x in v.get("kwargs", {}).items()})
    if "$enum" in v and set(v) == {"$enum", "value"}:
        return _resolve_class(v["$enum"])(v["value"])
    return {k: decode_tags(x) for k, x in v.items()}


def to_json(v):
    """Encode a Python result as JSON; floats that JSON cannot carry become {"$f64": bits}."""
    if v is None or isinstance(v, (bool, int, str)):
        return v
    if isinstance(v, float):
        return v if math.isfinite(v) else {"$f64": _f64_bits(v)}
    if isinstance(v, enum.Enum):
        return to_json(v.value)
    if isinstance(v, (list, tuple)):
        return [to_json(x) for x in v]
    if isinstance(v, dict):
        return {str(k): to_json(x) for k, x in v.items()}
    if isinstance(v, type):
        return {"$type": f"{v.__module__}.{v.__qualname__}"}
    if hasattr(v, "model_dump") and callable(v.model_dump):
        return to_json(v.model_dump(mode="json"))
    if dataclasses.is_dataclass(v):
        return {f.name: to_json(getattr(v, f.name)) for f in dataclasses.fields(v)}
    if isinstance(v, _dt.datetime):
        return _dt_out(v)
    if isinstance(v, (_dt.date, uuid.UUID)):
        return str(v)
    return {"$repr": repr(v)}


# ---- pyfmt --------------------------------------------------------------------------------


@fn("pyfmt.format")
def _format(a):
    args = decode_tags(_arg(a, "args", list, []))
    return _arg(a, "template", str).format(*args, **decode_tags(_arg(a, "kwargs", dict, {})))


@fn("pyfmt.escape_for_prompt")
def _escape_for_prompt(a):
    return _hs("engine.prompt_utils").escape_for_prompt(_arg(a, "text", str))


@fn("pyfmt.repr")
def _repr(a):
    return repr(decode_tags(_arg(a, "value", None, None)))


@fn("pyfmt.str")
def _str(a):
    return str(decode_tags(_arg(a, "value", None, None)))


@fn("pyfmt.strip")
def _strip(a):
    text, chars = _arg(a, "text", str), _arg(a, "chars", str, None)
    side = _arg(a, "side", str, "both")
    if side == "both":
        return text.strip(chars)
    if side == "left":
        return text.lstrip(chars)
    if side == "right":
        return text.rstrip(chars)
    raise OracleArgError(f"bad side {side!r}")


@fn("pyfmt.isspace")
def _isspace(a):
    return _arg(a, "text", str).isspace()


_CHAR_PROPS = (
    ("s", str.isspace),
    ("a", str.isalpha),
    ("n", str.isalnum),
    ("d", str.isdigit),
    ("D", str.isdecimal),
    ("N", str.isnumeric),
    ("p", str.isprintable),
    ("u", str.isupper),
    ("l", str.islower),
)


@fn("pyfmt.char_props")
def _char_props(a):
    """Per code point, the letters of the str predicates that hold (s a n d D N p u l)."""
    return ["".join(k for k, f in _CHAR_PROPS if f(c)) for c in _arg(a, "text", str)]


@fn("pyfmt.split")
def _split(a):
    return _arg(a, "text", str).split(_arg(a, "sep", str, None), _arg(a, "maxsplit", int, -1))


@fn("pyfmt.splitlines")
def _splitlines(a):
    return _arg(a, "text", str).splitlines(_arg(a, "keepends", bool, False))


@fn("pyfmt.slice")
def _slice(a):
    return _arg(a, "text", str)[_arg(a, "start", int, None) : _arg(a, "stop", int, None) : _arg(a, "step", int, None)]


@fn("pyfmt.len")
def _len(a):
    return len(_arg(a, "text", str))


@fn("pyfmt.title")
def _title(a):
    return _arg(a, "text", str).title()


@fn("pyfmt.capitalize")
def _capitalize(a):
    return _arg(a, "text", str).capitalize()


@fn("pyfmt.isoformat")
def _isoformat(a):
    d = _datetime(_arg(a, "dt"))
    return d.isoformat(_arg(a, "sep", str, "T"), _arg(a, "timespec", str, "auto"))


@fn("pyfmt.fromisoformat")
def _fromisoformat(a):
    return _dt_out(_dt.datetime.fromisoformat(_arg(a, "text", str)))


# Directives the server's prompts and text signals use; others are platform-specific in CPython.
_STRFTIME_OK = set("aAbBdHIjmMpSyYzZf%")


@fn("pyfmt.strftime")
def _strftime(a):
    fmt = _arg(a, "format", str)
    for m in re.finditer(r"%(.?)", fmt):
        if m.group(1) not in _STRFTIME_OK:
            raise OracleArgError(f"unsupported strftime directive %{m.group(1)}")
    return _datetime(_arg(a, "dt")).strftime(fmt)


@fn("pyfmt.round")
def _round(a):
    """Python round(x[, ndigits]) on a float; result as repr (int when ndigits is null)."""
    r = round(_float(_arg(a, "x")), _arg(a, "ndigits", int, None))
    return {"repr": repr(r), "f64": _f64_bits(r) if isinstance(r, float) else None}


@fn("pyfmt.str_float")
def _str_float(a):
    return str(_float(_arg(a, "x")))


@fn("pyfmt.format_spec")
def _format_spec(a):
    """format(x, spec) on a float, e.g. "%.9g"-style "{:.9g}" (embedding_to_pgvector)."""
    return format(_float(_arg(a, "x")), _arg(a, "spec", str))


# ---- pyjson -------------------------------------------------------------------------------


@fn("pyjson.dumps")
def _dumps(a):
    value = _arg(a, "value", None, None)
    if _arg(a, "tags", bool, False):
        value = decode_tags(value)
    seps = _arg(a, "separators", list, None)
    return json.dumps(
        value,
        ensure_ascii=_arg(a, "ensure_ascii", bool, True),
        indent=_arg(a, "indent", (int, str), None),
        separators=tuple(seps) if seps is not None else None,
        sort_keys=_arg(a, "sort_keys", bool, False),
        default=str if _arg(a, "default_str", bool, False) else None,
    )


_MODELS = {"StructuredDocument": ("engine.reflect.structured_doc", "StructuredDocument")}


@fn("pyjson.model_dump_json")
def _model_dump_json(a):
    name = _arg(a, "model", str)
    if name not in _MODELS:
        raise OracleArgError(f"unknown model {name!r}")
    mod, cls = _MODELS[name]
    model = getattr(_hs(mod), cls)
    return model.model_validate(_arg(a, "value", None, None)).model_dump_json(**_arg(a, "kwargs", dict, {}))


# ---- pyre ---------------------------------------------------------------------------------

_FLAGS = {"I": "IGNORECASE", "M": "MULTILINE", "S": "DOTALL", "X": "VERBOSE", "A": "ASCII", "U": "UNICODE"}


@lru_cache(maxsize=512)
def _compile(engine, pattern, flags):
    mod = {"re": re, "regex": regex}.get(engine)
    if mod is None:
        raise OracleArgError(f"bad engine {engine!r}")
    f = 0
    for c in flags:
        if c not in _FLAGS:
            raise OracleArgError(f"bad flag {c!r}")
        f |= getattr(mod, _FLAGS[c])
    return mod.compile(pattern, f)


def _rx(a):
    return _compile(_arg(a, "engine", str, "re"), _arg(a, "pattern", str), "".join(_arg(a, "flags", list, [])))


def _match_out(m):
    if m is None:
        return None
    return {"span": list(m.span()), "group": m.group(0), "groups": list(m.groups()), "groupdict": m.groupdict()}


@fn("pyre.match")
def _re_match(a):
    return _match_out(_rx(a).match(_arg(a, "text", str)))


@fn("pyre.search")
def _re_search(a):
    return _match_out(_rx(a).search(_arg(a, "text", str)))


@fn("pyre.fullmatch")
def _re_fullmatch(a):
    return _match_out(_rx(a).fullmatch(_arg(a, "text", str)))


@fn("pyre.findall")
def _re_findall(a):
    return _rx(a).findall(_arg(a, "text", str))


@fn("pyre.finditer")
def _re_finditer(a):
    return [_match_out(m) for m in _rx(a).finditer(_arg(a, "text", str))]


@fn("pyre.sub")
def _re_sub(a):
    return _rx(a).sub(_arg(a, "repl", str), _arg(a, "text", str), _arg(a, "count", int, 0))


@fn("pyre.split")
def _re_split(a):
    return _rx(a).split(_arg(a, "text", str), _arg(a, "maxsplit", int, 0))


@fn("pyre.classes")
def _re_classes(a):
    """Per code point, which of \\w \\d \\s match ("w","d","s" letters), and the \\b positions."""
    engine, text = _arg(a, "engine", str, "re"), _arg(a, "text", str)
    w, d, s = (_compile(engine, p, "") for p in (r"\w", r"\d", r"\s"))
    chars = ["".join(k for k, rx in (("w", w), ("d", d), ("s", s)) if rx.fullmatch(c)) for c in text]
    return {"chars": chars, "boundaries": [m.start() for m in _compile(engine, r"\b", "").finditer(text)]}


@fn("pyre.lower")
def _lower(a):
    return _arg(a, "text", str).lower()


@fn("pyre.upper")
def _upper(a):
    return _arg(a, "text", str).upper()


@fn("pyre.casefold")
def _casefold(a):
    return _arg(a, "text", str).casefold()


# ---- tokenizer (hindsight token_encoding via toktok) --------------------------------------


def _tok_text(a, key):
    """``key`` as str, or ``key + "_hex"`` as surrogatepass UTF-8 (lone surrogates, DV-12)."""
    hexed = _arg(a, key + "_hex", None, None)
    if hexed is None:
        return _arg(a, key), False
    if isinstance(hexed, list):
        return [bytes.fromhex(h).decode("utf-8", "surrogatepass") for h in hexed], True
    return bytes.fromhex(hexed).decode("utf-8", "surrogatepass"), True


def _tok_out(text, hexed):
    return text.encode("utf-8", "surrogatepass").hex() if hexed else text


@fn("tokenizer.count")
def _tok_count(a):
    text, _ = _tok_text(a, "text")
    if not isinstance(text, str):
        raise OracleArgError("text must be a string")
    return _hs("engine.token_encoding").count_tokens(text, _arg(a, "encoding", str, "o200k_base"))


@fn("tokenizer.truncate")
def _tok_truncate(a):
    te = _hs("engine.token_encoding")
    text, hexed = _tok_text(a, "text")
    if not isinstance(text, str):
        raise OracleArgError("text must be a string")
    r = te.truncate_to_tokens(text, _arg(a, "max_tokens", int), _arg(a, "encoding", str, "o200k_base"))
    return {"text": _tok_out(r.text, hexed), "original_tokens": r.original_tokens}


@fn("tokenizer.truncate_many")
def _tok_truncate_many(a):
    te = _hs("engine.token_encoding")
    texts, hexed = _tok_text(a, "texts")
    if not isinstance(texts, list):
        raise OracleArgError("texts must be a list")
    rs = te.truncate_many_to_tokens(texts, _arg(a, "max_tokens", int), _arg(a, "encoding", str, "o200k_base"))
    return [{"text": _tok_out(r.text, hexed), "original_tokens": r.original_tokens} for r in rs]


# ---- render (prompt builders by name, 09 §5.2) --------------------------------------------

_RENDER_MODULES = {
    "prompt_utils": "engine.prompt_utils",
    "retain": "engine.retain.fact_extraction",
    "consolidation": "engine.consolidation.prompts",
    "consolidator": "engine.consolidation.consolidator",
    "reflect": "engine.reflect.prompts",
    "reflect_tools": "engine.reflect.tools_schema",
    "delta_ops": "engine.reflect.delta_ops",
    "tools_via_schema": "engine.providers.tools_via_schema",
}


def _frozen_datetime(now):
    class _Frozen(_dt.datetime):
        @classmethod
        def now(cls, tz=None):
            if tz is None:
                return now if now.tzinfo is None else now.astimezone(_dt.timezone.utc).replace(tzinfo=None)
            return now.astimezone(tz) if now.tzinfo is not None else now.replace(tzinfo=tz)

    return _Frozen


@fn("render.call")
def _render(a):
    """Call a prompt builder: {"builder": "<module alias>.<function>", "args", "kwargs", "now"}.

    Arguments go through decode_tags. "now" pins reflect.prompts.datetime (H-8), as the goldens do.
    """
    alias, _, name = _arg(a, "builder", str).partition(".")
    if alias not in _RENDER_MODULES or not name:
        raise OracleArgError(f"unknown builder {a['builder']!r}")
    mod = _hs(_RENDER_MODULES[alias])
    f = getattr(mod, name, None)
    if not callable(f) or isinstance(f, type):
        raise OracleArgError(f"unknown builder {a['builder']!r}")
    import inspect

    if inspect.iscoroutinefunction(f):
        raise OracleArgError(f"builder {a['builder']!r} is async")
    args = decode_tags(_arg(a, "args", list, []))
    kwargs = decode_tags(_arg(a, "kwargs", dict, {}))
    now = _arg(a, "now", None, None)
    if now is None:
        return f(*args, **kwargs)
    rp = _hs("engine.reflect.prompts")
    saved = rp.datetime
    rp.datetime = _frozen_datetime(_datetime(now))
    try:
        return f(*args, **kwargs)
    finally:
        rp.datetime = saved


# ---- mock (MockLLM tables, 08 §14.3 p.3) ---------------------------------------------------


def _mock_llm():
    return _hs("engine.providers.mock_llm").MockLLM


@fn("mock.build_mock_facts")
def _mock_facts(a):
    return _mock_llm()._build_mock_facts(_arg(a, "messages", list))


@fn("mock.build_mock_consolidation")
def _mock_consolidation(a):
    """With "fact_ids" the response model is consolidator._build_fact_response_model(fact_ids), as in prod."""
    cons = _hs("engine.consolidation.consolidator")
    ids = _arg(a, "fact_ids", list, None)
    model = cons._FactBatchResponse if ids is None else cons._build_fact_response_model(ids)
    return _mock_llm()._build_mock_consolidation(_arg(a, "messages", list), model)


@fn("mock.compliant_tool_call")
def _mock_tool_call(a):
    li = _hs("engine.llm_interface")
    tc = _arg(a, "tool_choice", dict)
    choice = li.LLMToolChoice(li.LLMToolChoiceMode(_arg(tc, "mode", str)), _arg(tc, "function_name", str, None))
    r = _mock_llm()._compliant_tool_call(_arg(a, "tools", list), choice, _arg(a, "messages", list))
    return {
        "content": r.content,
        "finish_reason": r.finish_reason,
        "tool_calls": [{"id": c.id, "name": c.name, "arguments": c.arguments} for c in r.tool_calls],
    }


# ---- control (harness only) ---------------------------------------------------------------


@fn("_ctl.info")
def _info(a):
    from importlib.metadata import version

    return {
        "python": sys.version.split()[0],
        "platform": platform.system(),
        "machine": platform.machine(),
        "libc": "-".join(platform.libc_ver()),
        "hindsight_api_slim": version("hindsight-api-slim"),
        "regex": regex.__version__,
        "toktok": version("toktok-rs"),
        "pydantic": version("pydantic"),
        # C19: glibc leaves %Y unpadded below year 1000, macOS pads to 4 digits.
        "strftime_pads_year": _dt.datetime(999, 1, 1).strftime("%Y") == "0999",
        "functions": sorted(REGISTRY),
    }


@fn("_ctl.echo")
def _echo(a):
    return a


@fn("_ctl.sleep")
def _sleep(a):
    time.sleep(_float(_arg(a, "seconds")))
    return None


@fn("_ctl.exit")
def _exit(a):
    sys.stdout.flush()
    os._exit(_arg(a, "code", int, 3))


# Namespaces owned by later tasks live in ns_<name>.py, each with its functions and seeds().
NAMESPACE_MODULES = [importlib.import_module("ns_" + n) for n in ("pyiso", "tags", "config", "routing", "pyjson", "pyre", "binding", "apiresp", "operations", "graphview", "retain", "llm")]
NAMESPACE_MODULES.append(importlib.import_module("recall"))
NAMESPACE_MODULES.append(importlib.import_module("temporal"))
NAMESPACE_MODULES.append(importlib.import_module("ns_extract"))
NAMESPACE_MODULES.append(importlib.import_module("ns_jsonparse"))
NAMESPACE_MODULES.append(importlib.import_module("ns_jsonschema"))
NAMESPACE_MODULES.append(importlib.import_module("ns_llmtrace"))
NAMESPACE_MODULES.append(importlib.import_module("ns_embeddings"))
NAMESPACE_MODULES.append(importlib.import_module("ns_openaicompat"))
NAMESPACE_MODULES.append(importlib.import_module("ns_admin"))
NAMESPACE_MODULES.append(importlib.import_module("ns_worker"))
NAMESPACE_MODULES.append(importlib.import_module("ns_queue"))
NAMESPACE_MODULES.append(importlib.import_module("ns_phase4"))
NAMESPACE_MODULES.append(importlib.import_module("ns_p5"))
NAMESPACE_MODULES.append(importlib.import_module("ns_cons_prompts"))
NAMESPACE_MODULES.append(importlib.import_module("ns_reflectp"))
NAMESPACE_MODULES.append(importlib.import_module("ns_urlguard"))
NAMESPACE_MODULES.append(importlib.import_module("ns_deltap"))
NAMESPACE_MODULES.append(importlib.import_module("ns_mcpargs"))
NAMESPACE_MODULES.append(importlib.import_module("ns_webhooks"))
NAMESPACE_MODULES.append(importlib.import_module("ns_mcpencode"))
NAMESPACE_MODULES.append(importlib.import_module("ns_mcptools"))
NAMESPACE_MODULES.append(importlib.import_module("ns_banktemplate"))
