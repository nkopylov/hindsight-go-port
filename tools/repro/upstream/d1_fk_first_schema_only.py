"""D1: invalidated_mu_document_fkey is created only in the first schema migrated in a database.

Migrates two tenant schemas, lists the constraint per schema, then in each schema stores a document with one
archived (invalidated) fact and deletes the document.
"""

import asyncio
import os
import sys
import uuid

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402

SCHEMAS = ["tenant_a", "tenant_b"]


async def main(scratch):
    import asyncpg
    from hindsight_api.migrations import run_migrations

    os.environ.update(rig.BASE_ENV)
    c = rig.Cluster(scratch)
    url = c.start()
    trace, out = [], {}
    try:
        conn = await asyncpg.connect(url)
        for s in SCHEMAS:
            await conn.execute(f"CREATE SCHEMA {s}")
            await asyncio.to_thread(run_migrations, url, schema=s)
            trace.append(f"migrated schema {s}")
        for s in SCHEMAS:
            fk = await conn.fetchval(
                "SELECT count(*) FROM pg_constraint WHERE conname = 'invalidated_mu_document_fkey' "
                "AND conrelid = $1::regclass", f"{s}.invalidated_memory_units")
            await conn.execute(f"INSERT INTO {s}.banks (bank_id) VALUES ('b1')")
            await conn.execute(f"INSERT INTO {s}.documents (id, bank_id, original_text) VALUES ('doc-1', 'b1', 'x')")
            await conn.execute(
                f"INSERT INTO {s}.invalidated_memory_units (id, bank_id, document_id, text, fact_type) "
                "VALUES ($1, 'b1', 'doc-1', 'archived fact', 'world')", uuid.uuid4())
            await conn.execute(f"DELETE FROM {s}.documents WHERE id = 'doc-1' AND bank_id = 'b1'")
            left = await conn.fetchval(f"SELECT count(*) FROM {s}.invalidated_memory_units WHERE document_id = 'doc-1'")
            out[s] = {"fk_present": bool(fk), "archived_rows_left_after_document_delete": left}
            trace.append(f"{s}: fk {bool(fk)}, archived rows left after delete {left}")
        await conn.close()
    finally:
        c.stop()
    ok = out["tenant_a"]["fk_present"] and not out["tenant_b"]["fk_present"] and out["tenant_b"][
        "archived_rows_left_after_document_delete"] == 1

    class T:
        pass

    t = T()
    t.trace = trace
    return rig.result("D1", [], ok, t, out,
                      "the IF NOT EXISTS check on pg_constraint has no namespace filter")


if __name__ == "__main__":
    sys.exit(rig.run(main))
