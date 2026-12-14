"""F-P5-9 and FC5-1: how many pending refreshes of one mental model 1.3.0 can hold (plan phase 5, P5.22).

Part 1 (F-P5-9): parallel `POST .../mental-models/{id}/refresh` through the real app, first with every submit parked
behind a held lock on the bank row, then in free rounds. Part 2 (FC5-1): a failed refresh, a new submit, then
`POST .../operations/{id}/retry` of the failed one; and a transient failure of a running refresh after a new submit.

    .venv-ref/bin/python -I tools/repro/r1_refresh_submits.py
"""

import asyncio
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402

PARALLEL, ROUNDS = 8, 50
# As submitted: never claimed, folded into or re-queued (harness/sql/invariants/mm_one_submitted_refresh.sql).
PENDING = """SELECT count(*) AS pending, count(*) FILTER (WHERE updated_at = created_at AND next_retry_at IS NULL) AS as_submitted
  FROM async_operations WHERE operation_type = 'refresh_mental_model' AND status = 'pending'"""


async def main(scratch):
    async with rig.Rig(scratch) as r:
        import httpx

        from hindsight_api.api.http import create_app
        from hindsight_api.engine.memory_engine import MentalModelRefreshError

        app = create_app(r.engine, initialize_memory=False)
        bank = await r.bank()
        await r.sql("INSERT INTO mental_models (id, bank_id, subtype, name, description, source_query, content) "
                    "VALUES ('m', $1, 'pinned', 'M', ' ', 'q?', 'c')", bank)
        base = f"/v1/default/banks/{bank}"

        async def pending():
            return dict((await r.sql(PENDING))[0])

        async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://repro") as http:
            async def refresh():
                res = await http.post(f"{base}/mental-models/m/refresh")
                res.raise_for_status()
                return res.json()["operation_id"]

            from hindsight_api.engine.db_utils import acquire_with_retry

            async with acquire_with_retry(r.engine._require_backend()) as conn:
                async with conn.transaction():
                    await conn.fetchval("SELECT 1 FROM banks WHERE bank_id = $1 FOR NO KEY UPDATE", bank)
                    posts = [asyncio.create_task(refresh()) for _ in range(PARALLEL)]
                    waiting = 0
                    for _ in range(200):
                        waiting = (await r.sql("SELECT count(*) AS n FROM pg_stat_activity WHERE wait_event_type = 'Lock' "
                                               "AND query LIKE '%FOR NO KEY UPDATE%'"))[0]["n"]
                        if waiting == PARALLEL:
                            break
                        await asyncio.sleep(0.05)
            ids = await asyncio.gather(*posts)
            held = {"submits": PARALLEL, "waiting_on_the_bank_row": waiting, "operations_answered": len(set(ids)),
                    **await pending()}
            r.log(f"{waiting} of {PARALLEL} submits waited on the bank row; {held['pending']} pending row(s)")
            worst = 0
            for _ in range(ROUNDS):
                await r.sql("DELETE FROM async_operations")
                await asyncio.gather(*(refresh() for _ in range(PARALLEL)))
                worst = max(worst, (await pending())["pending"])
            r.log(f"{ROUNDS} free rounds of {PARALLEL} submits: at most {worst} pending row(s)")

            await r.sql("DELETE FROM async_operations")
            first = await refresh()
            t = (await r.claim("w1"))[0]
            refused = MentalModelRefreshError("refused (repro)", outcome="refresh_failed_error", reason="no_answer", retryable=False)
            await r.finish("w1", t, await r.start("w1", t), refused)
            second = await refresh()
            (await http.post(f"{base}/operations/{first}/retry")).raise_for_status()
            after_retry = await pending()
            r.log(f"failed {rig.short(first)} retried beside the pending {rig.short(second)}: {after_retry['pending']} pending rows")

            await r.sql("DELETE FROM async_operations")
            await refresh()
            t = (await r.claim("w1"))[0]
            body = await r.start("w1", t)
            await refresh()
            await r.finish("w1", t, body, rig.transient())
            after_backoff = await pending()
            r.log(f"a running refresh fails transiently beside a newer submit: {after_backoff['pending']} pending rows")
    duplicated = held["pending"] > 1 or worst > 1
    requeued = after_retry["pending"] == 2 and after_backoff["pending"] == 2
    ok = not duplicated and waiting == PARALLEL and requeued and after_retry["as_submitted"] == after_backoff["as_submitted"] == 1
    out = rig.result(
        "FC5-1", [], ok, r,
        {"f_p5_9_duplicate_submits": duplicated, "held_lock": held, "free_rounds_max_pending": worst,
         "after_operation_retry": after_retry, "after_transient_failure": after_backoff},
        "_submit_async_operation takes the bank row FOR NO KEY UPDATE whenever dedupe_in_flight_payload_key is set, so "
        "concurrent submits fold (F-P5-9 does not happen); retry_operation and the retry backoff put a row back to "
        "pending without looking for a pending peer",
    )
    return out


if __name__ == "__main__":
    sys.exit(rig.run(main))
