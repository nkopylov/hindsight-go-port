"""Python exception message formats for the worker (plan phase 4, P4.4; DV4-2).

Run: python -I tools/goldens/error_formats.py            # write the table and the Go class tables
     python -I tools/goldens/error_formats.py --check    # regenerate, compare byte for byte

Writes, from the production venv (.venv-ref):
  testdata/errors/class_map.tsv           one row per case: id, Go producer, Python class, its MRO,
                                          the error spec (tools/pyoracle/ns_worker.py) and the
                                          golden format_task_error(e) as a JSON string
  internal/worker/pyerrors/classes_gen.go asyncpg SQLSTATE -> class, and the MRO of every class
                                          the worker classifies by isinstance
"""

import argparse
import json
import os
import pathlib
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"
TSV = ROOT / "testdata" / "errors" / "class_map.tsv"
GO = ROOT / "internal" / "worker" / "pyerrors" / "classes_gen.go"

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("error_formats: hindsight_api is not importable; create .venv-ref first")

sys.path.insert(0, str(ROOT / "tools" / "pyoracle"))
import ns_worker  # noqa: E402

AT = "2026-03-14T13:00:00+00:00"
LONG = "x" * 120

# (id, Go producer, spec). The producer names the Go code that builds the same error:
# "spec" the shared spec builder of the worker tests (pydantic rows: its test model Fact),
# "openaicompat" the SDK status parser.
CASES = [
    ("openai-400-message", "openaicompat", {"cls": "openai-raw", "status": 400, "body": '{"error": {"message": "Invalid schema", "type": "invalid_request_error"}}'}),
    ("openai-401-message", "openaicompat", {"cls": "openai-raw", "status": 401, "body": '{"error": {"message": "No auth credentials found", "code": 401}}'}),
    ("openai-403-empty", "openaicompat", {"cls": "openai-raw", "status": 403, "body": ""}),
    ("openai-404-text", "openaicompat", {"cls": "openai-raw", "status": 404, "body": "Not Found"}),
    ("openai-409-flat", "openaicompat", {"cls": "openai-raw", "status": 409, "body": '{"message": "conflict"}'}),
    ("openai-422-list", "openaicompat", {"cls": "openai-raw", "status": 422, "body": '[{"message": "bad"}]'}),
    ("openai-429-message", "openaicompat", {"cls": "openai-raw", "status": 429, "body": '{"error": {"message": "Rate limit exceeded: free-models-per-min", "code": 429, "metadata": {"headers": {"X-RateLimit-Reset": "1773493200000"}}}}'}),
    ("openai-429-nomessage", "openaicompat", {"cls": "openai-raw", "status": 429, "body": '{"error": {"code": 429}}'}),
    ("openai-500-message", "openaicompat", {"cls": "openai-raw", "status": 500, "body": '{"error": {"message": "Internal Server Error", "code": 500}}'}),
    ("openai-500-emptymessage", "openaicompat", {"cls": "openai-raw", "status": 500, "body": '{"error": {"message": ""}}'}),
    ("openai-502-html", "openaicompat", {"cls": "openai-raw", "status": 502, "body": "<html>Bad Gateway</html>"}),
    ("openai-503-unicode", "openaicompat", {"cls": "openai-raw", "status": 503, "body": '{"error": {"message": "\\u0421\\u0435\\u0440\\u0432\\u0435\\u0440 \\u043f\\u0435\\u0440\\u0435\\u0433\\u0440\\u0443\\u0436\\u0435\\u043d"}}'}),
    ("openai-418", "openaicompat", {"cls": "openai-raw", "status": 418, "body": '{"error": {"message": "teapot"}}'}),
    ("openai-status-500", "spec", {"cls": "InternalServerError", "status": 500, "msg": "Error code: 500 - Internal Server Error"}),
    ("openai-status-429", "spec", {"cls": "RateLimitError", "status": 429, "msg": "Error code: 429"}),
    ("openai-status-401", "spec", {"cls": "AuthenticationError", "status": 401, "msg": "Error code: 401 - No auth credentials found"}),
    ("openai-connection", "spec", {"cls": "APIConnectionError"}),
    ("openai-timeout", "spec", {"cls": "APITimeoutError"}),
    ("pydantic-missing", "spec", {"cls": "pydantic", "msg": '{"text": "a"}'}),
    ("pydantic-type", "spec", {"cls": "pydantic", "msg": '{"text": 3, "count": "many"}'}),
    ("pydantic-not-object", "spec", {"cls": "pydantic", "msg": '["a"]'}),
    ("value-error", "spec", {"cls": "ValueError", "msg": "bank_id is required for batch retain task"}),
    ("runtime-error", "spec", {"cls": "RuntimeError", "msg": "Fact extraction failed after 3 attempts"}),
    ("timeout-empty", "spec", {"cls": "TimeoutError"}),
    ("exception-unicode", "spec", {"cls": "Exception", "msg": "Привет, été \U0001f600"}),
    ("invalid-retain", "spec", {"cls": "InvalidRetainRequestError", "msg": "update_mode='append' requires a document_id"}),
    ("content-policy", "spec", {"cls": "ProviderContentPolicyError", "msg": "The provider refused the request on content-policy grounds"}),
    ("provider-auth", "spec", {"cls": "ProviderAuthError", "msg": "openrouter rejected the credentials (HTTP 401)"}),
    ("rate-limit-reset", "spec", {"cls": "ProviderRateLimitResetError", "msg": "quota resets at 2026-03-14 13:00:00+00:00", "at": AT}),
    ("embeddings-unavailable", "spec", {"cls": "EmbeddingsUnavailableError", "msg": "embeddings backend unavailable: Connection error."}),
    ("bank-deleted", "spec", {"cls": "BankDeletedError", "msg": "bank bank-a was deleted while the job ran"}),
    ("append-conflict", "spec", {"cls": "ConcurrentAppendConflict", "msg": "document doc-1 changed while the append was extracted"}),
    ("store-write-conflict", "spec", {"cls": "StoreWriteConflict", "msg": "precondition failed"}),
    ("not-implemented", "spec", {"cls": "NotImplementedError", "msg": "task type consolidation is not ported yet"}),
    ("pg-unique", "spec", {"cls": "pg", "code": "23505", "msg": 'duplicate key value violates unique constraint "memory_units_pkey"', "detail": "Key (id)=(00000000-0000-4000-8000-000000000001) already exists."}),
    ("pg-fk", "spec", {"cls": "pg", "code": "23503", "msg": 'insert or update on table "unit_entities" violates foreign key constraint "unit_entities_unit_id_fkey"', "detail": 'Key (unit_id)=(00000000-0000-4000-8000-000000000001) is not present in table "memory_units".'}),
    ("pg-not-null", "spec", {"cls": "pg", "code": "23502", "msg": 'null value in column "text" of relation "memory_units" violates not-null constraint'}),
    ("pg-check", "spec", {"cls": "pg", "code": "23514", "msg": 'new row for relation "async_operations" violates check constraint "async_operations_status_check"', "hint": "check the status"}),
    ("pg-exclusion", "spec", {"cls": "pg", "code": "23P01", "msg": "conflicting key value violates exclusion constraint"}),
    ("pg-integrity-unknown", "spec", {"cls": "pg", "code": "23999", "msg": "unknown integrity code"}),
    ("pg-dimensions", "spec", {"cls": "pg", "code": "22000", "msg": "different vector dimensions 1536 and 384"}),
    ("pg-reembed-guard", "spec", {"cls": "pg", "code": "HS503", "msg": "writes are shed: re-embedding to openai:text-embedding-3-small:1536"}),
    ("pg-undefined-table", "spec", {"cls": "pg", "code": "42P01", "msg": 'relation "public.async_operations" does not exist'}),
    ("pg-deadlock", "spec", {"cls": "pg", "code": "40P01", "msg": "deadlock detected", "detail": "Process 1 waits for ShareLock on transaction 2; blocked by process 3."}),
    ("pg-canceled", "spec", {"cls": "pg", "code": "57014", "msg": "canceling statement due to statement timeout"}),
    ("chained-cause", "spec", {"cls": "RuntimeError", "msg": "retain failed", "cause": {"cls": "ValueError", "msg": "inner"}}),
    ("go-wrapped-pg", "spec", {"cls": "go-wrap", "msg": "insert units", "cause": {"cls": "pg", "code": "23505", "msg": "duplicate key"}}),
    ("long-message", "spec", {"cls": "RuntimeError", "msg": LONG}),
]

# Classes the worker tests with isinstance, beyond the asyncpg ones.
MRO_CLASSES = [
    ("builtins", n) for n in ("Exception", "ValueError", "RuntimeError", "TimeoutError", "NotImplementedError", "KeyError", "TypeError", "OSError")
] + [
    ("hindsight_api.engine.memory_engine", "InvalidRetainRequestError"),
    ("hindsight_api.engine.memory_engine", "MentalModelRefreshError"),
    ("hindsight_api.engine.llm_interface", "ProviderContentPolicyError"),
    ("hindsight_api.engine.llm_interface", "ProviderAuthError"),
    ("hindsight_api.engine.llm_interface", "ProviderUnavailableError"),
    ("hindsight_api.engine.llm_interface", "ProviderRateLimitResetError"),
    ("hindsight_api.engine.llm_interface", "OutputTooLongError"),
    ("hindsight_api.engine.retain.embedding_utils", "EmbeddingsUnavailableError"),
    ("hindsight_api.engine.bank_life", "BankDeletedError"),
    ("hindsight_api.engine.retain.types", "ConcurrentAppendConflict"),
    ("hindsight_api.engine.memories.base", "StoreWriteConflict"),
    ("hindsight_api.engine.memories.base", "StoreWriteUnavailable"),
    ("hindsight_api.worker.exceptions", "RetryTaskAt"),
    ("hindsight_api.worker.exceptions", "DeferOperation"),
    ("asyncpg.exceptions._base", "UnknownPostgresError"),
    ("json", "JSONDecodeError"),
    ("pydantic", "ValidationError"),
    ("hindsight_api.knowledge.media", "MediaError"),
    ("hindsight_api.knowledge.media", "MediaWorkError"),
    ("hindsight_api.knowledge.embedders", "UnsupportedModalityError"),
    ("hindsight_api.engine.aiohttp_session", "UpstreamHTTPError"),
] + [
    ("aiohttp", n) for n in ("ClientError", "ClientConnectionError", "ClientOSError", "ClientConnectorError", "ClientConnectorDNSError",
                             "ClientPayloadError", "ClientResponseError", "ServerConnectionError", "ServerDisconnectedError",
                             "ServerTimeoutError", "SocketTimeoutError", "ConnectionTimeoutError")
] + [
    ("openai", n) for n in ("APIStatusError", "BadRequestError", "AuthenticationError", "PermissionDeniedError", "NotFoundError",
                            "ConflictError", "UnprocessableEntityError", "RateLimitError", "InternalServerError",
                            "APIConnectionError", "APITimeoutError", "APIResponseValidationError")
]


def _mro(cls):
    out = []
    for c in cls.__mro__:
        if c in (BaseException, object):
            break
        out.append(c.__name__)
    return out


def _tsv():
    rows = ["id\tgo\tclass\tmro\tspec\tstr"]
    fmt = ns_worker._hs("worker.exceptions").format_task_error
    for cid, producer, spec in CASES:
        e = ns_worker.build_error(spec)
        rows.append("\t".join([cid, producer, type(e).__name__, ",".join(_mro(type(e))),
                               json.dumps(spec, ensure_ascii=False, sort_keys=True),
                               json.dumps(fmt(e), ensure_ascii=False)]))
    return "\n".join(rows) + "\n"


def _go():
    import importlib

    from asyncpg.exceptions._base import PostgresMessageMeta

    states = sorted(PostgresMessageMeta._message_map.items())
    mros = {}
    for _code, cls in states:
        mros[cls.__name__] = _mro(cls)
    for mod, name in MRO_CLASSES:
        mros[name] = _mro(getattr(importlib.import_module(mod), name))
    lines = [
        "// Code generated by tools/goldens/error_formats.py from the production venv; DO NOT EDIT.",
        "",
        "package pyerrors",
        "",
        "// asyncpgClasses is the asyncpg exception class of each SQLSTATE; any other code is UnknownPostgresError.",
        "var asyncpgClasses = map[string]string{",
    ]
    lines += [f"\t{json.dumps(code)}: {json.dumps(cls.__name__)}," for code, cls in states]
    lines += ["}", "", "// mro is each known class with its bases, nearest first, up to Exception.", "var mro = map[string][]string{"]
    for name in sorted(mros):
        lines.append(f"\t{json.dumps(name)}: {{{', '.join(json.dumps(n) for n in mros[name])}}},")
    lines += ["}", ""]
    return subprocess.run(["gofmt"], input="\n".join(lines), capture_output=True, text=True, check=True).stdout


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--check", action="store_true")
    a = ap.parse_args()
    out = {TSV: _tsv(), GO: _go()}
    if a.check:
        bad = [str(p.relative_to(ROOT)) for p, text in out.items() if not p.exists() or p.read_text() != text]
        if bad:
            sys.exit(f"error_formats: differs: {', '.join(bad)}")
        print(f"error_formats: {len(CASES)} format rows, class tables identical")
        return
    for p, text in out.items():
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)
    print(f"error_formats: wrote {len(CASES)} format rows and {GO.relative_to(ROOT)}")


if __name__ == "__main__":
    main()
