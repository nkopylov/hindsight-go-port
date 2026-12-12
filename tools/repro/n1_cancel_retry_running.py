"""N1 (Q1/Q1c/Q1w/Q1x: NoDoubleExecution, KeySerial, BankSerial, RetryBound, AllowedTransitions): cancel and
retry of a running operation.

cancel_operation flips the running row to 'cancelled' while its executor keeps running; retry_operation turns it
back into 'pending' without looking for a live executor (memory_engine.py:23194-23220). Arms:
  double    - a second claim runs the same operation while the first execution runs (NoDoubleExecution);
  key/bank  - the first execution then completes the re-claimed row (guard NOT IN completed/failed/cancelled),
              which frees the document key / bank while the second execution still runs, and the next peer is
              claimed beside it (KeySerial with retains, BankSerial with scoped consolidations);
  lost      - the first execution completes the re-queued 'pending' row: the requested retry never runs
              (pending -> completed, AllowedTransitions);
  retries   - both executions decide retry-or-fail on their own claim-time retry_count while every retry write
              adds one, so retry_count passes worker_max_retries (RetryBound).
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def double_and_key(r, kind):
    bank = await r.bank(f"n1-{kind}")
    if kind == "key":
        a = await r.submit_retain_items([{"content": "one", "document_id": "doc-1"}], bank)
    else:
        a = await r.submit_consolidation(bank_id=bank)
    c1 = await r.claim(f"{kind}-w1")
    e1 = await r.start(f"{kind}-w1", c1[0])
    await r.cancel(a, bank)
    await r.retry_op(a, bank)
    c2 = await r.claim(f"{kind}-w2")
    e2 = await r.start(f"{kind}-w2", c2[0]) if c2 else None
    double = e2 is not None and e2.op_id == a and not e1.ended.is_set()
    await r.finish(f"{kind}-w1", c1[0], e1)
    mid = await r.status(a)
    r.log(f"first execution of {rig.short(a)} ends while the second runs: row {mid}")
    if kind == "key":
        b = await r.submit_retain_items([{"content": "two", "document_id": "doc-1"}], bank)
    else:
        b = await r.submit_consolidation(bank_id=bank)
    c3 = await r.claim(f"{kind}-w3")
    e3 = await r.start(f"{kind}-w3", c3[0]) if c3 else None
    peer = e3 is not None and e3.op_id == b and not e2.ended.is_set()
    if e3 is not None:
        await r.finish(f"{kind}-w3", c3[0], e3)
    if e2 is not None:
        await r.finish(f"{kind}-w2", c2[0], e2)
    return double, peer, {"row_after_first_execution_ended": mid,
                          "peer_claimed_while_second_execution_runs": peer,
                          "final": {"a": await r.status(a), "b": await r.status(b)}}


async def submit_one(r, kind, bank, doc):
    if kind == "webhook":
        return await r.submit_webhook(bank)
    return await r.submit_retain_items([{"content": "one", "document_id": doc}], bank)


async def double_only(r, kind):
    bank = await r.bank(f"n1-double-{kind}")
    a = await submit_one(r, kind, bank, "doc-4")
    c1 = await r.claim(f"d{kind}-w1")
    e1 = await r.start(f"d{kind}-w1", c1[0])
    await r.cancel(a, bank)
    await r.retry_op(a, bank)
    c2 = await r.claim(f"d{kind}-w2")
    e2 = await r.start(f"d{kind}-w2", c2[0]) if c2 else None
    double = e2 is not None and e2.op_id == a and not e1.ended.is_set()
    await r.finish(f"d{kind}-w1", c1[0], e1)
    if e2 is not None:
        await r.finish(f"d{kind}-w2", c2[0], e2)
    return double


async def lost_retry(r, kind="retain"):
    bank = await r.bank(f"n1-lost-{kind}")
    a = await submit_one(r, kind, bank, "doc-2")
    c1 = await r.claim(f"lost-{kind}-w1")
    e1 = await r.start(f"lost-{kind}-w1", c1[0])
    await r.cancel(a, bank)
    await r.retry_op(a, bank)
    await r.finish(f"lost-{kind}-w1", c1[0], e1)
    after = await r.status(a)
    r.log(f"the execution that was cancelled ends normally: re-queued row {rig.short(a)} -> {after}")
    again = await r.claim(f"lost-{kind}-w2")
    return after == "completed" and not again, {"requeued_row_after_old_execution": after,
                                                 "claims_after": [x.operation_id for x in again]}


async def retry_bound(r, kind="retain", limit=3):
    bank = await r.bank(f"n1-retries-{kind}")
    a = await submit_one(r, kind, bank, "doc-3")
    live = []
    c = await r.claim(f"rb-{kind}-w0")
    live.append((f"rb-{kind}-w0", c[0], await r.start(f"rb-{kind}-w0", c[0])))
    await r.cancel(a, bank)
    await r.retry_op(a, bank)
    counts = []
    for i in range(1, limit + 2):
        c = await r.claim(f"rb-{kind}-w{i}")
        if not c:
            break
        live.append((f"rb-{kind}-w{i}", c[0], await r.start(f"rb-{kind}-w{i}", c[0])))
        w, t, e = live.pop(0)
        await r.finish(w, t, e, rig.transient())
        row = await r.row(a)
        counts.append(row["retry_count"])
        r.log(f"an older execution fails transiently: {rig.short(a)} {row['status']}, retry_count {row['retry_count']}")
        if row["status"] != "pending":
            break
        await r.tick(a)
    peak = max(counts) if counts else 0
    for w, t, e in live:
        await r.finish(w, t, e, rig.transient())
    final = await r.row(a)
    return peak > limit, {"retry_count_after_each_retry_write": counts, "limit": limit,
                      "final": {"status": final["status"], "retry_count": final["retry_count"]}}


async def main(scratch):
    async with rig.Rig(scratch) as r:
        r.log("--- double execution + key (retain)")
        dk, kk, key_obs = await double_and_key(r, "key")
        r.log("--- double execution + bank (scoped consolidation)")
        db, bb, bank_obs = await double_and_key(r, "bank")
        r.log("--- lost retry")
        lost, lost_obs = await lost_retry(r)
        r.log("--- retry bound (retain, worker_max_retries 3)")
        rb, rb_obs = await retry_bound(r)
        r.log("--- webhook_delivery: double execution, lost retry, retry bound (MAX_ATTEMPTS - 1 = 5)")
        dw = await double_only(r, "webhook")
        lw, lw_obs = await lost_retry(r, "webhook")
        rw, rw_obs = await retry_bound(r, "webhook", 5)
    arms = {"NoDoubleExecution (retain)": dk, "KeySerial": kk, "NoDoubleExecution (consolidation)": db,
            "BankSerial": bb, "AllowedTransitions (P->C, retain)": lost, "RetryBound (retain)": rb,
            "NoDoubleExecution (webhook)": dw, "AllowedTransitions (P->C, webhook)": lw, "RetryBound (webhook)": rw}
    return rig.result(
        "N1", ["Q1.NoDoubleExecution", "Q1.KeySerial", "Q1.RetryBound", "Q1.AllowedTransitions",
               "Q1c.NoDoubleExecution", "Q1c.BankSerial", "Q1c.AllowedTransitions",
               "Q1w.NoDoubleExecution", "Q1w.RetryBound", "Q1w.AllowedTransitions",
               "Q1x.NoDoubleExecution", "Q1x.RetryBound", "Q1x.AllowedTransitions"],
        all(arms.values()), r,
        {"arms": arms, "key": key_obs, "bank": bank_obs, "lost": lost_obs, "retries": rb_obs,
         "webhook_lost": lw_obs, "webhook_retries": rw_obs},
        "retry_operation re-queues a cancelled row whose executor still runs; the old executor's writes are guarded "
        "only against 'cancelled' and terminal rows, so it completes or re-queues the row the new claim owns",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
