"""routing.* oracle functions (internal/httpapi/router, plan P1.16)."""

from oracle_fns import _arg, fn


@fn("routing.compile_path")
def _compile_path(a):
    from starlette.routing import compile_path

    regex, fmt, convertors = compile_path(_arg(a, "path", str))
    return {"regex": regex.pattern, "format": fmt, "convertors": {k: type(v).__name__ for k, v in convertors.items()}}


def seeds():
    out = []
    for path in ("/health", "/v1/default/banks/{bank_id}", "/v1/default/files/download/{key:path}", "/x/{n:int}/{f:float}/{u:uuid}"):
        out.append(("routing.compile_path", {"path": path}, "ok"))
    out.append(("routing.compile_path", {"path": "/x/{a}/{a}"}, "ValueError"))
    return out
