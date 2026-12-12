"""Database snapshots before every consolidation batch (plan P4.20); never part of a normal run.

tools/oracle/consolidation_snapshots.sh puts this directory on PYTHONPATH and sets
P420_SNAPSHOT_DIR. Each call of consolidator._process_memory_batch then first copies every table
of the server's schema (alembic_version aside) to <dir>/<bank_id>/<n>/<table>.csv, with a header,
and writes the call's arguments to batch.json; tools/oracle/consolidation_driver.py replays the
call on that state.
"""

import importlib.abc
import importlib.util
import itertools
import json
import os
import sys

_DIR = os.environ.get("P420_SNAPSHOT_DIR", "")
_MODULE = "hindsight_api.engine.consolidation.consolidator"
_counters: dict[str, itertools.count] = {}


async def _snapshot(path: str) -> list[str]:
    import asyncpg

    os.makedirs(path)
    conn = await asyncpg.connect(os.environ["HINDSIGHT_API_DATABASE_URL"])
    try:
        tables = [
            r["table_name"]
            for r in await conn.fetch(
                "SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() "
                "AND table_type = 'BASE TABLE' AND table_name <> 'alembic_version' ORDER BY table_name"
            )
        ]
        for t in tables:
            await conn.copy_from_table(t, output=os.path.join(path, t + ".csv"), format="csv", header=True)
    finally:
        await conn.close()
    return tables


def _plain(v):
    """A memory dict value as JSON: datetimes as {"$dt": isoformat}, UUIDs as strings."""
    import datetime as dt
    import uuid

    if isinstance(v, dt.datetime):
        return {"$dt": v.isoformat()}
    if isinstance(v, uuid.UUID):
        return str(v)
    if isinstance(v, (list, tuple)):
        return [_plain(x) for x in v]
    if isinstance(v, dict):
        return {k: _plain(x) for k, x in v.items()}
    return v


def _wrap(module) -> None:
    orig = module._process_memory_batch

    async def _process_memory_batch(pool, memory_engine, llm_config, bank_id, memories, request_context, perf=None,
                                    config=None, obs_tags_override=None, mark_consolidated_ids=None):
        n = next(_counters.setdefault(bank_id, itertools.count(1)))
        path = os.path.join(_DIR, bank_id, f"{n:02d}")
        tables = await _snapshot(path)
        with open(os.path.join(path, "batch.json"), "w") as f:
            json.dump({
                "bank_id": bank_id,
                "memories": [{k: _plain(v) for k, v in m.items()} for m in memories],
                "obs_tags_override": obs_tags_override,
                "mark_consolidated_ids": None if mark_consolidated_ids is None else [str(i) for i in mark_consolidated_ids],
                "tables": tables,
            }, f, indent=2)
        return await orig(pool, memory_engine, llm_config, bank_id, memories, request_context, perf=perf, config=config,
                          obs_tags_override=obs_tags_override, mark_consolidated_ids=mark_consolidated_ids)

    module._process_memory_batch = _process_memory_batch


class _Finder(importlib.abc.MetaPathFinder):
    def find_spec(self, name, path, target=None):
        if name != _MODULE:
            return None
        sys.meta_path.remove(self)
        spec = importlib.util.find_spec(name)
        exec_module = spec.loader.exec_module

        def exec_and_wrap(module):
            exec_module(module)
            _wrap(module)

        spec.loader.exec_module = exec_and_wrap
        return spec


if _DIR:
    sys.meta_path.insert(0, _Finder())
