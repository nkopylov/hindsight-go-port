"""N3 (Q1n.RetryBound, Q1.RetryBound): a folded append's retry_count follows its primary's retry decision.

A transient error of a folded execution re-queues every member with retry_count + 1 (_schedule_retry_all,
worker/poller.py:969-971), but the retry-or-fail decision reads only the primary's claim-time retry_count
(memory_engine.py:5481-5491). An append that already spent its retries alone is folded under an older append
with a low count, passes worker_max_retries (3) and runs a fifth time.

Path: the older append t1 is deferred (provider quota, no retry spent); the younger t2 runs alone three times and
fails transiently each time (retry_count 3, its last own attempt is still to come); t1 comes back, t2 folds under
it, the execution fails transiently: t1's count 0 decides retry, t2's count becomes 4. TLC's 27-state trace takes
another route (both re-queued together, then t2 ready before t1); in the code both members get the same
next_retry_at, so that exact order needs this deferral to separate them.
"""

import datetime as dt
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def main(scratch):
    async with rig.Rig(scratch) as r:
        from hindsight_api.engine.llm_interface import ProviderRateLimitResetError

        bank = await r.bank()
        t1 = await r.submit_append("doc-1", "turn 1", bank)
        c = await r.claim("w1")
        e = await r.start("w1", c[0])
        await r.finish("w1", c[0], e, ProviderRateLimitResetError(
            dt.datetime.now(dt.timezone.utc) + dt.timedelta(hours=1), "quota resets in an hour (repro)"))
        r.log(f"t1 {rig.short(t1)} deferred an hour (no retry spent)")
        t2 = await r.submit_append("doc-1", "turn 2", bank)
        attempts = {t1: 1, t2: 0}
        for _ in range(3):
            c = await r.claim("w1")
            if not c or c[0].operation_id != t2:
                break
            attempts[t2] += 1
            e = await r.start("w1", c[0])
            await r.finish("w1", c[0], e, rig.transient())
            row = await r.row(t2)
            r.log(f"t2 alone fails transiently: retry_count {row['retry_count']}")
            await r.tick(t2)
        await r.tick(t1)
        c = await r.claim("w1")
        folded = bool(c) and c[0].operation_id == t1 and t2 in c[0].folded_operation_ids
        for x in c[0].all_operation_ids if c else []:
            attempts[x] += 1
        e = await r.start("w1", c[0])
        await r.finish("w1", c[0], e, rig.transient())
        rows = {"t1": await r.row(t1), "t2": await r.row(t2)}
        r.log(f"folded execution fails transiently: t1 retry_count {rows['t1']['retry_count']}, "
              f"t2 retry_count {rows['t2']['retry_count']} ({rows['t2']['status']})")
        await r.tick(t1)
        await r.tick(t2)
        c = await r.claim("w1")
        for x in c[0].all_operation_ids if c else []:
            attempts[x] += 1
        if c:
            e = await r.start("w1", c[0])
            await r.finish("w1", c[0], e)
        final = {"t1": await r.row(t1), "t2": await r.row(t2)}
    ok = folded and rows["t2"]["retry_count"] > 3 and rows["t2"]["status"] == "pending" and attempts[t2] > 4
    return rig.result(
        "N3", ["Q1n.RetryBound", "Q1.RetryBound"], ok, r,
        {"t2_retry_count_after_folded_failure": rows["t2"]["retry_count"], "worker_max_retries": 3,
         "t2_attempts": attempts[t2], "t2_folded_under_t1": folded,
         "final": {k: {"status": v["status"], "retry_count": v["retry_count"]} for k, v in final.items()}},
        "the primary's claim-time retry_count decides retry for the whole fold, and every member's count is "
        "incremented; a member at its limit is re-queued with count 4 and runs a fifth time",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
