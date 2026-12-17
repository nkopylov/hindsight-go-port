"""F11 (Q8.NoStrandedParent, Q8h.NoStrandedParent): a batch_retain parent whose children ended 'failed' and
'cancelled' stays 'pending' forever once the cancel's rollup is lost.

The cancel route commits the child's 'cancelled' first and rolls it up to the parent in a second, best-effort
transaction (memory_engine.py:23151-23155). The repro makes that second transaction fail (the fault a DB error or a
process exit between the two leaves). Then neither startup reconcile (Q8) nor the GET-status self-heal (Q8h)
terminalizes the parent: both count only 'completed'/'failed' children as finished.
"""

import datetime as dt
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def main(scratch):
    env = {"HINDSIGHT_API_RETAIN_BATCH_TOKENS": "8", "HINDSIGHT_API_WORKER_MAX_RETRIES": "0"}
    async with rig.Rig(scratch, env) as r:
        bank = await r.bank()
        from hindsight_api.models import RequestContext

        items = [{"content": "alpha bravo charlie delta echo foxtrot golf", "document_id": "doc-a"},
                 {"content": "hotel india juliet kilo lima mike november", "document_id": "doc-b"}]
        sub = await r.engine.submit_async_retain(bank, items, request_context=RequestContext(internal=True))
        parent = sub["operation_id"]
        kids = [str(x["operation_id"]) for x in await r.sql(
            "SELECT operation_id FROM async_operations WHERE result_metadata::jsonb @> $1::jsonb "
            "ORDER BY (result_metadata->>'sub_batch_index')::int",
            json.dumps({"parent_operation_id": parent}))]
        r.log(f"submit batch retain: parent {rig.short(parent)}, children {[rig.short(k) for k in kids]}")
        if len(kids) != 2:
            return rig.result("F11", ["Q8.NoStrandedParent", "Q8h.NoStrandedParent"], False, r,
                              {"children": len(kids)}, "setup did not split the batch into two children")

        c = await r.claim("w1", max_slots=1)
        first = c[0].operation_id
        second = kids[1] if first == kids[0] else kids[0]
        e = await r.start("w1", c[0])
        await r.finish("w1", c[0], e, rig.transient())
        r.log(f"child {rig.short(first)} -> {await r.status(first)} (retries exhausted); parent "
              f"{await r.status(parent)}")

        original = r.engine._maybe_update_parent_operation

        async def lost(*a, **k):
            raise ConnectionError("connection lost between the cancel and its rollup (repro fault)")

        r.engine._maybe_update_parent_operation = lost
        try:
            await r.cancel(second, bank)
        finally:
            r.engine._maybe_update_parent_operation = original
        r.log(f"cancel rollup lost: parent {await r.status(parent)}")

        w2 = r.poller("w2")
        started = (await r.sql("SELECT now() AT TIME ZONE 'UTC' AS t"))[0]["t"].replace(tzinfo=dt.timezone.utc)
        await w2._run_recovery(started)
        after_reconcile = await r.status(parent)
        r.log(f"startup recovery + _reconcile_orphaned_parents: parent {after_reconcile}")
        got = await r.get_status(parent)
        after_get = await r.status(parent)
        r.log(f"after GET status: parent row {after_get}")
        await r.claim("w2")
        final = {"parent": await r.status(parent), "children": {rig.short(k): await r.status(k) for k in kids}}
    q8 = after_reconcile == "pending"
    q8h = got["status"] == "pending" and after_get == "pending"
    return rig.result(
        "F11", ["Q8.NoStrandedParent", "Q8h.NoStrandedParent"], q8 and q8h, r,
        {"Q8": {"parent_after_reconcile": after_reconcile, "confirmed": q8},
         "Q8h": {"get_status_answer": got["status"], "parent_after_get": after_get,
                 "child_statuses_in_answer": [x["status"] for x in got.get("child_operations", [])],
                 "confirmed": q8h},
         "final": final},
        "_reconcile_orphaned_parents (worker/poller.py:1909) and the GET self-heal (memory_engine.py:23003-23008) "
        "treat a 'cancelled' child as still live, so a parent with children {failed, cancelled} is never "
        "terminalized; only the cancel's own rollup (which counts 'cancelled' as done) would have done it",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
