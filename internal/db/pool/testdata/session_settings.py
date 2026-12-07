"""What the reference's connection pool sends on each connection, built from the server env.

Run with the reference interpreter and the server env: python -I session_settings.py DSN
MemoryEngine.initialize() runs as the server runs it (embeddings probe included) with migrations,
LLM verification and model loading off, up to asyncpg.create_pool, which is intercepted. Its
init (new connection) and setup (each acquire) hooks then run on a real connection to DSN through
a recorder. Prints one JSON object: the pool arguments, the statements each hook sent, and
current_setting() of every GUC named in them.
"""

import asyncio
import json
import sys

import asyncpg

from hindsight_api.engine.memory_engine import MemoryEngine


class _Captured(Exception):
    pass


async def main(dsn: str) -> None:
    captured = {}
    real_create_pool = asyncpg.create_pool

    async def fake_create_pool(dsn_arg, **kwargs):
        captured.update(kwargs, dsn=dsn_arg)
        raise _Captured

    asyncpg.create_pool = fake_create_pool
    engine = MemoryEngine(run_migrations=False, skip_llm_verification=True)
    engine._use_pg0 = False
    engine.db_url = dsn
    engine.query_analyzer.load = lambda: None

    async def noop():
        return None

    engine._cross_encoder_reranker.cross_encoder.initialize = noop
    try:
        await engine.initialize()
    except _Captured:
        pass
    asyncpg.create_pool = real_create_pool

    conn = await asyncpg.connect(dsn, statement_cache_size=0)
    try:

        class Recorder:
            def __init__(self):
                self.statements = []

            async def execute(self, query, *args):
                self.statements.append({"sql": query, "args": list(args)})
                return await conn.execute(query, *args)

        hooks = {}
        for hook in ("init", "setup"):
            rec = Recorder()
            if captured.get(hook) is not None:
                await captured[hook](rec)
            hooks[hook] = rec.statements
        names = []
        for st in hooks["init"]:
            if st["sql"].startswith("SELECT set_config($1"):
                names.extend(st["args"][0::2])
            elif "'application_name'" in st["sql"]:
                names.append("application_name")
        show = {n: await conn.fetchval("SELECT current_setting($1)", n) for n in names}
    finally:
        await conn.close()
    print(
        json.dumps(
            {
                "min_size": captured["min_size"],
                "max_size": captured["max_size"],
                "command_timeout": captured["command_timeout"],
                "timeout": captured["timeout"],
                "statement_cache_size": captured["statement_cache_size"],
                "init": hooks["init"],
                "setup": hooks["setup"],
                "show": show,
            }
        )
    )


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1]))
