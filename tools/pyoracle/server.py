"""JSON-lines oracle server for differential fuzzing (plan P0.13, D2).

Run: .venv-ref/bin/python -I tools/pyoracle/server.py

One request per line on stdin, one response per line on stdout, in order:
  {"id": <any>, "fn": "<name>", "args": {...}}
  -> {"id": <same>, "ok": true, "result": <json>}
  -> {"id": <same>, "ok": false, "error_class": "<type(e).__name__>", "error_msg": "<str(e)>"}
Server-side classes: ProtocolError (bad line), UnknownFunction, OracleArgError (bad args),
OracleEncodeError (result not encodable). Lone surrogates are refused in both directions (H-7).
"""

import json
import os
import sys

# -I leaves the script directory off sys.path.
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))


def _error(rid, cls, msg):
    return {"id": rid, "ok": False, "error_class": cls, "error_msg": msg}


def handle(raw, registry, to_json, arg_error):
    try:
        req = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, ValueError) as e:
        return _error(None, "ProtocolError", f"{type(e).__name__}: {e}")
    if not isinstance(req, dict):
        return _error(None, "ProtocolError", "request is not an object")
    rid = req.get("id")
    name, args = req.get("fn"), req.get("args", {})
    if not isinstance(name, str):
        return _error(rid, "ProtocolError", "fn is not a string")
    try:
        json.dumps(args, ensure_ascii=False).encode("utf-8")
    except UnicodeEncodeError:
        return _error(rid, "ProtocolError", "lone surrogate in args (H-7)")
    f = registry.get(name)
    if f is None:
        return _error(rid, "UnknownFunction", name)
    try:
        result = to_json(f(args))
    except arg_error as e:
        return _error(rid, "OracleArgError", str(e))
    except Exception as e:
        return _error(rid, type(e).__name__, str(e))
    return {"id": rid, "ok": True, "result": result}


def encode(resp):
    try:
        return (json.dumps(resp, ensure_ascii=False, allow_nan=False, separators=(",", ":")) + "\n").encode("utf-8")
    except (UnicodeEncodeError, ValueError) as e:
        err = _error(resp.get("id"), "OracleEncodeError", f"{type(e).__name__}: {e}")
        return (json.dumps(err, ensure_ascii=True, separators=(",", ":")) + "\n").encode("ascii")


def main():
    out = os.fdopen(os.dup(1), "wb")
    # Libraries print warnings at import (hindsight config); keep them off the protocol stream.
    os.dup2(2, 1)
    import oracle_fns

    for raw in sys.stdin.buffer:
        out.write(encode(handle(raw, oracle_fns.REGISTRY, oracle_fns.to_json, oracle_fns.OracleArgError)))
        out.flush()


if __name__ == "__main__":
    main()
