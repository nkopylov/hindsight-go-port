"""F7 (Q9.CronOnePerFire): two scheduler processes queue two refreshes of one mental model for one cron fire.

Both processes run MaintenanceLoop._run_scheduled_mm_refresh (engine/maintenance.py:643-797). Both discover the
model as due and stale; p1 submits, the refresh runs and completes; p2's submit comes after that, finds nothing
in flight (skip_if_in_flight looks at pending/processing only) and queues a second refresh for the same fire.
Barriers hold each process just before its submit.
"""

import asyncio
import contextvars
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402

PROC = contextvars.ContextVar("proc", default=None)


async def main(scratch):
    async with rig.Rig(scratch) as r:
        bank = await r.bank()
        from hindsight_api.engine.maintenance import MaintenanceLoop
        from hindsight_api.engine.retain import embedding_utils
        from hindsight_api.models import RequestContext

        dim = r.engine.embeddings.dimension

        async def zero_vectors(_backend, texts, *a, **k):
            return [[0.0] * dim for _ in texts]

        embedding_utils.generate_embeddings_batch = zero_vectors
        mm = await r.engine.create_mental_model(
            bank, "daily", "what happened today", "nothing yet",
            trigger={"refresh_cron": "* * * * *"}, request_context=RequestContext(internal=True))
        mm_id = mm["id"]
        await r.sql("UPDATE mental_models SET last_refreshed_at = now() - interval '1 hour', "
                    "last_memory_seen_at = now() - interval '1 hour' WHERE id = $1", mm_id)
        await r.sql("INSERT INTO memory_units (bank_id, text) VALUES ($1, 'a fact written after the last refresh')",
                    bank)
        r.log(f"mental model {mm_id} with refresh_cron '* * * * *', last refreshed an hour ago (a fire has passed), "
              "one memory written since")

        barriers = {"p1": asyncio.Event(), "p2": asyncio.Event()}
        at_barrier = {"p1": asyncio.Event(), "p2": asyncio.Event()}
        original = r.engine.submit_async_refresh_mental_model

        async def held_submit(*a, **k):
            p = PROC.get()
            if p in barriers:
                at_barrier[p].set()
                r.log(f"{p}: discovered the model as due and stale; holds before its submit")
                await barriers[p].wait()
            res = await original(*a, **k)
            r.log(f"{p}: submit_async_refresh_mental_model -> "
                  + ("deduplicated" if res.get("deduplicated") else f"queued {rig.short(res.get('operation_id'))}"))
            return res

        r.engine.submit_async_refresh_mental_model = held_submit

        async def tick(p):
            PROC.set(p)
            await MaintenanceLoop(r.engine)._run_scheduled_mm_refresh()

        t1 = asyncio.create_task(tick("p1"))
        await asyncio.wait_for(at_barrier["p1"].wait(), 30)
        t2 = asyncio.create_task(tick("p2"))
        await asyncio.wait_for(at_barrier["p2"].wait(), 30)
        barriers["p1"].set()
        await t1

        c = await r.claim("w1")
        e = await r.start("w1", c[0])

        async def refreshed():
            await r.sql("UPDATE mental_models SET last_refreshed_at = now(), last_memory_seen_at = now() "
                        "WHERE id = $1", mm_id)

        await r.finish("w1", c[0], e, refreshed)
        r.log(f"refresh {rig.short(c[0].operation_id)} -> {await r.status(c[0].operation_id)}; "
              "model last_refreshed_at = now()")
        barriers["p2"].set()
        await t2
        ops = await r.sql(
            "SELECT operation_id, status FROM async_operations WHERE operation_type = 'refresh_mental_model' "
            "AND task_payload->>'mental_model_id' = $1 ORDER BY created_at", mm_id)
        r.engine.submit_async_refresh_mental_model = original
    statuses = [o["status"] for o in ops]
    ok = len(ops) == 2 and statuses[0] == "completed" and statuses[1] == "pending"
    return rig.result(
        "F7", ["Q9.CronOnePerFire"], ok, r,
        {"refresh_operations_for_one_fire": [{"id": rig.short(str(o["operation_id"])), "status": o["status"]}
                                             for o in ops]},
        "discovery and the staleness check are reads; the in-flight dedupe at submit (memory_engine.py:23924-24040) "
        "sees no pending/processing refresh once the first one completed, so the second process queues another "
        "refresh for the same cron fire",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
