"""Schema steps of the reference, run as the server runs them, for the schema gate.

python -I ref.py migrate URL SCHEMA DIM      run_migrations_for_schemas as MemoryEngine.initialize calls it
python -I ref.py create-bank URL SCHEMA BANK the lazy bank create (row + per-bank vector indexes)
python -I ref.py delete-bank URL SCHEMA BANK the bank row delete, then the per-bank index drop

The server env comes from the caller; HS_REF_SRC, when set, is a source tree whose hindsight_api
is imported instead of the installed one. Logs go to stderr at INFO; the last stdout line is JSON:
{"ok": true} or {"error": str(exc), "type": ...}.
"""

import asyncio
import json
import logging
import os
import sys


def migrate(url: str, schema: str, dim: int) -> None:
    from hindsight_api.config import get_config
    from hindsight_api.migrations import run_migrations_for_schemas

    config = get_config()
    run_migrations_for_schemas(
        url,
        [schema],
        concurrency=config.migration_concurrency,
        migration_database_url=config.migration_database_url,
        embedding_dimension=dim,
        vector_extension=config.vector_extension,
        text_search_extension=config.text_search_extension,
        pg_search_tokenizer=config.text_search_extension_pg_search_tokenizer,
        ensure_extensions=True,
        store_owned_memories=False,
    )


async def _conn(url: str, schema: str):
    import asyncpg

    from hindsight_api.engine.db.postgresql import PostgresConnection
    from hindsight_api.schema_context import _current_schema

    _current_schema.set(schema)
    raw = await asyncpg.connect(url, statement_cache_size=0)
    return raw, PostgresConnection(raw)


async def create_bank(url: str, schema: str, bank: str) -> None:
    from hindsight_api.engine.db.ops_postgresql import PostgreSQLOps
    from hindsight_api.engine.retain import bank_utils

    raw, conn = await _conn(url, schema)
    try:
        async with conn.transaction():
            await bank_utils.create_bank_row_on_conn(conn, bank, ops=PostgreSQLOps())
    finally:
        await raw.close()


async def delete_bank(url: str, schema: str, bank: str) -> None:
    from hindsight_api.engine.db.ops_postgresql import PostgreSQLOps
    from hindsight_api.engine.retain import bank_utils
    from hindsight_api.engine.schema import fq_table

    raw, conn = await _conn(url, schema)
    try:
        async with conn.transaction():
            internal_id = await conn.fetchval(
                f"DELETE FROM {fq_table('banks')} WHERE bank_id = $1 RETURNING internal_id", bank
            )
        if internal_id:
            await bank_utils.drop_bank_vector_indexes(conn, str(internal_id), ops=PostgreSQLOps())
    finally:
        await raw.close()


def main() -> None:
    logging.basicConfig(level=logging.INFO, stream=sys.stderr, format="%(levelname)s %(name)s: %(message)s")
    cmd, url, schema, arg = sys.argv[1:5]
    if os.environ.get("HS_REF_SRC"):
        sys.path.insert(0, os.environ["HS_REF_SRC"])
    try:
        if cmd == "migrate":
            migrate(url, schema, int(arg))
        elif cmd == "create-bank":
            asyncio.run(create_bank(url, schema, arg))
        elif cmd == "delete-bank":
            asyncio.run(delete_bank(url, schema, arg))
        else:
            raise SystemExit(f"unknown command {cmd!r}")
    except Exception as exc:  # noqa: BLE001 - reported to the caller
        print(json.dumps({"error": str(exc), "type": type(exc).__name__}))
        sys.exit(3)
    print(json.dumps({"ok": True}))


if __name__ == "__main__":
    main()
