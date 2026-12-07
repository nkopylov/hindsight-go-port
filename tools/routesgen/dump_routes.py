"""Dump the reference app's routes in matching order as JSON (plan P1.16).

Run: PYTHONHASHSEED=0 .venv-ref/bin/python -P -s tools/routesgen/dump_routes.py
The app is built with a stub engine; its lifespan never runs.
"""

import enum
import json
import sys
import types


def _closure_op(call):
    for cell in call.__closure__ or ():
        v = cell.cell_contents
        if isinstance(v, enum.Enum):
            return str(v.value)
        if isinstance(v, str):
            return v
    return None


def _deps(dependant):
    pending, out = [dependant], []
    while pending:
        d = pending.pop()
        out.append(d)
        pending.extend(d.dependencies)
    return out


def _body_names(route):
    from hindsight_api.api.unknown_params import _known_body_names

    names = _known_body_names(getattr(route, "body_field", None))
    return None if names is None else sorted(names)


def _model_name(m):
    if m is None:
        return ""
    return getattr(m, "__name__", repr(m))


def dump():
    import fastapi.routing as fr

    from hindsight_api.api.http import create_app

    app = create_app(types.SimpleNamespace(audit_logger=None))
    out = []
    for ctx in fr.iter_route_contexts(app.routes):
        r = ctx.original_route
        methods = list(ctx.methods or r.methods or [])
        row = {
            "kind": type(r).__name__,
            "name": ctx.name or r.name,
            "path": ctx.path or r.path,
            "path_format": ctx.path_format,
            "regex": ctx.path_regex.pattern,
            "methods": methods,
            "allow": ", ".join(methods),
            "convertors": {k: type(v).__name__ for k, v in ctx.param_convertors.items()},
            "include_in_schema": bool(getattr(r, "include_in_schema", False)),
        }
        if isinstance(r, fr.APIRoute):
            deps = _deps(r.dependant)
            query = set()
            for d in deps:
                for p in d.query_params:
                    query.add(p.name)
                    if isinstance(getattr(p, "alias", None), str):
                        query.add(p.alias)
            admit = precheck = ""
            for d in deps:
                fn = getattr(d.call, "__name__", "")
                if fn == "_admit_dep":
                    admit = _closure_op(d.call) or ""
                elif fn == "_precheck_dep":
                    precheck = _closure_op(d.call) or ""
            body_model = r.body_field.field_info.annotation if r.body_field is not None else None
            row.update(
                {
                    "operation_id": r.unique_id,
                    "status_code": r.status_code or 0,
                    "response_model": _model_name(r.response_model),
                    "body_model": _model_name(body_model),
                    "query": sorted(query),
                    "path_params": sorted(p.name for p in r.dependant.path_params),
                    "body": _body_names(r),
                    "reports_unknown": hasattr(r, "_known_query"),
                    "admission": admit,
                    "precheck": precheck,
                }
            )
        out.append(row)
    return out


if __name__ == "__main__":
    json.dump(dump(), sys.stdout, indent=1, sort_keys=True)
    sys.stdout.write("\n")
