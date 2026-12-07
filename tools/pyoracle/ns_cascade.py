"""cascade.* oracle functions (internal/store/pg, internal/operations/submit, plan P1.25).

The deletion-cascade primitives run by the reference engine against a real database: every call
opens its own event loop and an engine shell on args.database_url (no migrations, no models, no
worker), runs, and closes the pool. Loaded only by cascade_server.py, which needs a database.
"""

import asyncio
import os
import uuid
from datetime import datetime

from oracle_fns import _arg, _hs, fn


async def _engine(url):
    me = _hs("engine.memory_engine").MemoryEngine(db_url=url, run_migrations=False, skip_llm_verification=True)
    await me._backend.initialize(url, min_size=1, max_size=2)
    me._pool = me._backend.get_pool()
    me._config_resolver = _hs("config_resolver").ConfigResolver(backend=me._backend, tenant_extension=me._tenant_extension)
    me._initialized = True
    return me


def _run(a, body):
    url = _arg(a, "database_url", str)

    async def main():
        me = await _engine(url)
        try:
            return await body(me)
        finally:
            await me._backend.shutdown()

    return asyncio.run(main())


def _ctx():
    return _hs("models").RequestContext(internal=True)


def _result(d):
    """A submit result with the operation id reduced to whether there is one."""
    out = dict(d)
    if "operation_id" in out:
        out["operation_id"] = out["operation_id"] is not None
    return out


@fn("cascade.tx")
def _tx(a):
    """Steps in one transaction on one connection, the way a delete path runs them.

    steps: [{"op": sweep|sweep_store|relink|prune|links|sql|fail, ...}]. Returns each step's
    result, and the observations the sweeps noted as removed (id -> sources) with the swept facts.
    A failing step rolls the transaction back and is returned as {"error": class}.
    """
    bank = _arg(a, "bank_id", str)
    steps = _arg(a, "steps", list)
    dh = _hs("engine.document_history")
    fs = _hs("engine.retain.fact_storage")
    gm = _hs("engine.graph_maintenance")
    graph = _hs("engine.memories.pg.graph")
    writes = _hs("engine.memories.pg.writes")
    fq = _hs("engine.schema").fq_store_table

    async def body(me):
        results = []
        with dh.track_observation_changes() as changes:
            try:
                async with me._backend.acquire() as conn:
                    async with conn.transaction():
                        for s in steps:
                            op = s["op"]
                            if op == "sweep":
                                results.append(await fs.delete_stale_observations_for_memories(
                                    conn, bank, s["fact_ids"], ops=me._backend.ops))
                            elif op == "sweep_store":
                                results.append(await writes.delete_stale_observations(
                                    conn=conn, ops=me._backend.ops, fq_table=fq, bank_id=bank,
                                    fact_ids=s["fact_ids"], also_lock=[uuid.UUID(x) for x in s["also_lock"]]))
                            elif op == "relink":
                                results.append(await gm.enqueue_relink_victims(
                                    conn, bank, s["unit_ids"], include_affected_units=s.get("include_affected", False)))
                            elif op == "prune":
                                results.append(await gm.enqueue_entity_prune_candidates(conn, bank, s["unit_ids"]))
                            elif op == "links":
                                await graph._ops_for(conn).delete_unit_links(
                                    conn, fq("memory_links"), bank, s["unit_ids"], keep_link_types=s.get("keep"))
                                results.append(None)
                            elif op == "sql":
                                await conn.execute(s["sql"])
                                results.append(None)
                            elif op == "fail":
                                raise RuntimeError("rollback")
            except RuntimeError as e:
                results.append({"error": str(e)})
        return {"results": results, "removed": changes.removed, "swept": sorted(changes.swept_facts)}

    return _run(a, body)


@fn("cascade.submit_consolidation")
def _submit_consolidation(a):
    async def body(me):
        return _result(await me.submit_async_consolidation(
            _arg(a, "bank_id", str), request_context=_ctx(),
            observation_scopes=_arg(a, "observation_scopes", list, None),
            pending_refresh_tags=_arg(a, "pending_refresh_tags", list, None),
            caller_requested=_arg(a, "caller_requested", bool, False)))

    return _run(a, body)


@fn("cascade.submit_graph_maintenance")
def _submit_graph_maintenance(a):
    async def body(me):
        return _result(await me.submit_async_graph_maintenance(
            _arg(a, "bank_id", str), request_context=_ctx(),
            dedupe_excludes_operation_id=_arg(a, "dedupe_excludes_operation_id", str, None),
            force_sweep=_arg(a, "force_sweep", bool, False)))

    return _run(a, body)


@fn("cascade.submit_vector_index_maintenance")
def _submit_vector_index(a):
    """With HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS set to args.min_rows for the call."""
    cfg = _hs("config")
    vih = _hs("engine.vector_index_health")
    key = "HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS"
    saved = os.environ.get(key)
    os.environ[key] = str(_arg(a, "min_rows", int))
    cfg.clear_config_cache()
    trigger = vih.CoverageTrigger.GREW if _arg(a, "grew", bool) else vih.CoverageTrigger.SHRANK

    async def body(me):
        return _result(await me.submit_async_vector_index_maintenance(
            _arg(a, "bank_id", str), request_context=_ctx(), trigger=trigger))

    try:
        return _run(a, body)
    finally:
        if saved is None:
            os.environ.pop(key, None)
        else:
            os.environ[key] = saved
        cfg.clear_config_cache()


@fn("cascade.submit_refresh")
def _submit_refresh(a):
    async def body(me):
        return _result(await me.submit_async_refresh_mental_model(
            _arg(a, "bank_id", str), _arg(a, "mental_model_id", str), request_context=_ctx(),
            skip_if_in_flight=_arg(a, "skip_if_in_flight", bool, False),
            automatic=_arg(a, "automatic", bool, False), mode=_arg(a, "mode", str, None)))

    return _run(a, body)


@fn("cascade.retracted_refresh")
def _retracted_refresh(a):
    async def body(me):
        return await me._submit_refreshes_for_retracted_grounding(_arg(a, "bank_id", str), request_context=_ctx())

    return _run(a, body)


@fn("cascade.append_events")
def _append_events(a):
    """append_operation_events with DocumentEvent(**e) for each of args.events (created_at given)."""
    dh = _hs("engine.document_history")
    events = []
    for e in _arg(a, "events", list):
        e = dict(e)
        e["created_at"] = datetime.fromisoformat(e["created_at"])
        events.append(dh.DocumentEvent(**e))

    async def body(me):
        await dh.append_operation_events(me._backend, _arg(a, "operation_id", str, None), events)

    return _run(a, body)
