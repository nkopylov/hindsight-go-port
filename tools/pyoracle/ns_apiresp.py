"""apiresp.* oracle functions (internal/httpapi/apiresp, plan P1.18)."""

import enum
import types
import typing

from oracle_fns import OracleArgError, _arg, decode_tags, fn

_STATE = {}


def _walk(tp, classes):
    from pydantic import BaseModel

    origin = typing.get_origin(tp)
    if origin is typing.Literal:
        return
    if origin is not None:
        for a in typing.get_args(tp):
            _walk(a, classes)
        return
    if not isinstance(tp, type):
        return
    if issubclass(tp, BaseModel) or issubclass(tp, enum.Enum):
        prev = classes.get(tp.__name__)
        if prev is tp:
            return
        if prev is not None:
            raise RuntimeError(f"two classes named {tp.__name__}: {prev!r}, {tp!r}")
        classes[tp.__name__] = tp
        if issubclass(tp, BaseModel):
            for f in tp.model_fields.values():
                _walk(f.annotation, classes)


def _models():
    """Response classes by schema name, and the route response field of each route's model.

    Every class reachable from a route's response model, keyed by __name__ (FastAPI's schema name,
    before any -Output suffix). The reference app runs with a stub engine, as in routing.*."""
    if "classes" in _STATE:
        return _STATE["classes"], _STATE["fields"]
    import fastapi.routing as fr

    from hindsight_api.api.http import create_app

    app = create_app(types.SimpleNamespace(audit_logger=None))
    classes, fields = {}, {}
    for ctx in fr.iter_route_contexts(app.routes):
        r = ctx.original_route
        if not isinstance(r, fr.APIRoute) or r.response_field is None:
            continue
        _walk(r.response_model, classes)
        name = getattr(r.response_model, "__name__", None)
        if name is not None:
            fields.setdefault(name, r.response_field)
    _STATE["classes"], _STATE["fields"] = classes, fields
    return classes, fields


def _class(schema):
    classes, _ = _models()
    name = schema[: -len("-Output")] if schema.endswith("-Output") else schema
    if name not in classes:
        raise OracleArgError(f"unknown response schema {schema!r}")
    return name, classes[name]


@fn("apiresp.models")
def _models_info(a):
    """Per response class: kind, the model's extra policy and its serialized field names in order."""
    from pydantic import BaseModel

    classes, fields = _models()
    out = {}
    for name, cls in sorted(classes.items()):
        if issubclass(cls, BaseModel):
            names = [f.serialization_alias or f.alias or k for k, f in cls.model_fields.items() if not f.exclude]
            out[name] = {"kind": "model", "extra": cls.model_config.get("extra"), "fields": names, "route": name in fields}
        else:
            out[name] = {"kind": "enum", "values": [m.value for m in cls]}
    return out


@fn("apiresp.dump")
def _dump(a):
    """The JSON FastAPI sends for a response of this schema.

    A route's response model goes through the route's own response field (validate, then
    serialize_json by alias, as get_request_handler does); a nested model through a TypeAdapter
    with the same options. "value" is decoded with decode_tags."""
    from pydantic import TypeAdapter

    name, cls = _class(_arg(a, "schema", str))
    value = decode_tags(_arg(a, "value", dict))
    _, fields = _models()
    field = fields.get(name) if _arg(a, "via_route", bool, True) else None
    if field is not None:
        v, errors = field.validate(value, {}, loc=("response",))
        if errors:
            raise ValueError(f"response validation: {errors}")
        return field.serialize_json(v, by_alias=True).decode("utf-8")
    ta = TypeAdapter(cls)
    return ta.dump_json(ta.validate_python(value), by_alias=True).decode("utf-8")


def seeds():
    t = {"$datetime": {"y": 2024, "mo": 5, "d": 6, "h": 7, "mi": 8, "s": 9, "us": 120000, "tz": "utc"}}
    return [
        ("apiresp.models", {}, "ok"),
        ("apiresp.dump", {"schema": "LivenessResponse", "value": {"status": "alive", "version": "1", "uptime_seconds": {"$f64": "3ff0000000000000"}}}, "ok"),
        ("apiresp.dump", {"schema": "DocumentEvent", "value": {"document_id": "d", "kind": "retain", "created_at": t}}, "ok"),
        ("apiresp.dump", {"schema": "TagItem", "value": {"tag": "a", "count": 1, "extra": 2}, "via_route": False}, "ok"),
        ("apiresp.dump", {"schema": "MemoryGraphNodeData", "value": {"id": "1", "label": "l", "text": "t", "date": "d", "context": "c", "entities": "None", "color": "#fff", "x": [1, None]}}, "ok"),
        ("apiresp.dump", {"schema": "NoSuchResponse", "value": {}}, "OracleArgError"),
    ]
