"""The oracle server with the database-backed reflect.tools_on_db function (ns_reflect_tools) registered.

Run: .venv-ref/bin/python -I tools/pyoracle/reflect_tools_server.py; same protocol as server.py. It needs a
database, and is meant to run under the harness clock (libfaketime).
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import server  # noqa: E402


def main():
    out = os.fdopen(os.dup(1), "wb")
    os.dup2(2, 1)
    import ns_reflect_tools  # noqa: F401
    import oracle_fns

    for raw in sys.stdin.buffer:
        out.write(server.encode(server.handle(raw, oracle_fns.REGISTRY, oracle_fns.to_json, oracle_fns.OracleArgError)))
        out.flush()


if __name__ == "__main__":
    main()
