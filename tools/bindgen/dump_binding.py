"""Dump what FastAPI binds per route of the reference app, as JSON (plan P1.17).

Run: PYTHONHASHSEED=0 .venv-ref/bin/python -P -s tools/bindgen/dump_binding.py
Routes are numbered in the flattened order of tools/routesgen. Each parameter carries the pydantic
core schema FastAPI validates it with, reduced to plain JSON: Python objects become names,
definition refs lose their id suffix, dict-keyed fields become ordered lists.
"""

import enum
import json
import re
import sys
import types

_SKIP = {"metadata", "serialization", "custom_init", "root_model", "computed_fields", "post_init"}
_REF_ID = re.compile(r":\d+$")


def _ref(r):
    return _REF_ID.sub("", r)


def _fn_name(f):
    name = getattr(f, "__qualname__", None) or getattr(f, "__name__", None) or type(f).__name__
    return f"{getattr(f, '__module__', '?')}.{name}"


def _function(f):
    out = {"name": _fn_name(f)}
    if out["name"] == "hindsight_api.pagination.trim_to.<locals>.<lambda>":
        cells = dict(zip(f.__code__.co_freevars, (c.cell_contents for c in f.__closure__ or ())))
        out["cap"] = cells["cap"]
    return out


def _value(v):
    if v is None or isinstance(v, (bool, int, float, str)):
        return v
    if isinstance(v, enum.Enum):
        return _value(v.value)
    if isinstance(v, (list, tuple)):
        return [_value(x) for x in v]
    if isinstance(v, dict):
        return {str(k): _value(x) for k, x in v.items()}
    if isinstance(v, (set, frozenset)):
        return sorted(_value(x) for x in v)
    return {"repr": repr(v)}


def conv(s, defs):
    """One core-schema node as JSON; definitions are collected into defs."""
    t = s["type"]
    out = {"type": t}
    for k, v in s.items():
        if k in _SKIP or k == "type":
            continue
        if k == "ref":
            out["ref"] = _ref(v)
        elif k == "schema_ref":
            out["schema_ref"] = _ref(v)
        elif k == "cls":
            out["cls"] = v.__name__
            if isinstance(v, type) and issubclass(v, enum.Enum):
                out["members"] = [_value(m.value) for m in v]
        elif k == "members":
            continue
        elif k == "config":
            out["config"] = {ck: _value(cv) for ck, cv in v.items() if ck in (
                "title", "extra_fields_behavior", "validate_by_name", "validate_by_alias", "populate_by_name",
                "loc_by_alias", "str_strip_whitespace", "strict", "from_attributes", "serialize_by_alias")}
        elif k == "definitions":
            for d in v:
                defs[_ref(d["ref"])] = conv(d, defs)
        elif k == "fields" and t in ("model-fields", "typed-dict", "dataclass-args"):
            items = v.items() if isinstance(v, dict) else ((f["name"], f) for f in v)
            out["fields"] = [{"name": name, **conv(f, defs)} for name, f in items]
        elif k == "choices" and t == "union":
            out["choices"] = [
                {"label": c[1], "schema": conv(c[0], defs)} if isinstance(c, tuple) else {"schema": conv(c, defs)}
                for c in v
            ]
        elif k == "choices" and t == "tagged-union":
            out["choices"] = [{"tag": _value(tag), "schema": conv(c, defs)} for tag, c in v.items()]
        elif k == "function":
            out["function"] = {"type": v.get("type"), **_function(v["function"])} if isinstance(v, dict) else _function(v)
        elif k == "default_factory":
            out["default_factory"] = _fn_name(v)
        elif isinstance(v, dict) and isinstance(v.get("type"), str):
            out[k] = conv(v, defs)
        else:
            out[k] = _value(v)
    return out


def _param(field, location, defs):
    from fastapi.dependencies.utils import _get_param_aliases, _get_param_model, _is_json_field
    from fastapi._compat.shared import field_annotation_is_sequence
    from fastapi import params

    fi = field.field_info
    out = {
        "in": location,
        "name": field.name,
        "aliases": [list(p) for p in _get_param_aliases(field)],
        "required": fi.is_required(),
        "default": None if fi.is_required() else _value(field.default),
        "validate_default": bool(fi.validate_default),
        "sequence": bool(field_annotation_is_sequence(fi.annotation)) and not _is_json_field(field),
        "form": isinstance(fi, params.Form),
        "file": isinstance(fi, params.File),
        "embed": bool(getattr(fi, "embed", False)),
        "schema": conv(field._type_adapter.core_schema, defs),
    }
    if _get_param_model(field) is not None:
        out["param_model"] = True
    return out


def _dependant(d, defs, top):
    from fastapi.dependencies.utils import _should_embed_body_fields, _get_form_models

    out = {
        "call": _fn_name(d.call) if d.call is not None else "",
        "params": [_param(f, "path", defs) for f in d.path_params]
        + [_param(f, "query", defs) for f in d.query_params]
        + [_param(f, "header", defs) for f in d.header_params]
        + [_param(f, "cookie", defs) for f in d.cookie_params],
        "deps": [_dependant(s, defs, None) for s in d.dependencies],
    }
    if d.body_params:
        out["body"] = [_param(f, "body", defs) for f in d.body_params]
        embed = top["embed"] if top is not None else False
        out["single_body"] = (
            len(d.body_params) == 1
            and not embed
            and not _should_embed_body_fields(d.body_params)
            and not _get_form_models(d.body_params[0])
        )
    return out


def dump():
    import fastapi.routing as fr

    from hindsight_api.api.http import FileRetainRequest, create_app
    from hindsight_api.api.unknown_params import _known_body_names
    from hindsight_api.knowledge.routes import KnowledgeIngestFilesOptions
    from fastapi import params

    app = create_app(types.SimpleNamespace(audit_logger=None))
    routes, defs = [], {}
    for index, ctx in enumerate(fr.iter_route_contexts(app.routes)):
        r = ctx.original_route
        if not isinstance(r, fr.APIRoute):
            continue
        body_field = r.body_field
        top = {"embed": bool(r._embed_body_fields)}
        known_body = _known_body_names(body_field)
        row = {
            "index": index,
            "name": ctx.name or r.name,
            "path": ctx.path or r.path,
            "methods": sorted(ctx.methods or r.methods or []),
            "reports_unknown": hasattr(r, "_known_query"),
            "known_query": sorted(getattr(r, "_known_query", ())),
            "path_params": sorted(getattr(r, "_path_params", ())),
            "known_body": None if known_body is None else sorted(known_body),
            "body_form": bool(body_field is not None and isinstance(body_field.field_info, params.Form)),
            "has_body": body_field is not None,
            "embed_body": top["embed"],
            "dependant": _dependant(r.dependant, defs, top),
        }
        routes.append(row)
    # The file upload routes validate their "request" form field with these models by hand.
    defs["hindsight_api.api.http.FileRetainRequest"] = conv(FileRetainRequest.__pydantic_core_schema__, defs)
    defs["hindsight_api.knowledge.routes.KnowledgeIngestFilesOptions"] = conv(
        KnowledgeIngestFilesOptions.__pydantic_core_schema__, defs
    )
    return {"routes": routes, "definitions": dict(sorted(defs.items()))}


if __name__ == "__main__":
    json.dump(dump(), sys.stdout, indent=1, sort_keys=True, ensure_ascii=False)
    sys.stdout.write("\n")
