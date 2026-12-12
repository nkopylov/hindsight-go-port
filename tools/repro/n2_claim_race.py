"""N2 (Q1n.KeySerial, Q1cn.BankSerial, and the same trace in Q1/Q1c): two claim transactions put two rows of one
document key (or one bank) into 'processing'.

The older peer is deferred (its next_retry_at in the future). Claim transaction T1 (worker w1) takes the younger
peer, which the predicates allow because the older one is not claimable; a barrier holds T1 between its claim
query and its commit. The older peer's next_retry_at passes (Tick). Claim T2 (worker w2) reads the younger peer as
'pending' and younger, so it does not block, and takes the older one. Both commit.
Key arm: two retains of one document. Bank arm: two scoped consolidations of one bank (the Hermes form).
"""

import asyncio
import datetime as dt
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


def hold_claims(r):
    ops = r.engine._require_backend().ops
    original = ops.claim_tasks
    state = {"worker": None, "reached": asyncio.Event(), "go": asyncio.Event()}

    async def claim_tasks(conn, table, worker_id, *a, **k):
        res = await original(conn, table, worker_id, *a, **k)
        if worker_id == state["worker"]:
            state["worker"] = None
            r.log(f"{worker_id}: claim transaction locked {[rig.short(str(x['operation_id'])) for x in res.rows]}; "
                  "held before commit")
            state["reached"].set()
            await state["go"].wait()
        return res

    ops.claim_tasks = claim_tasks
    return state


async def arm(r, state, kind):
    from hindsight_api.engine.llm_interface import ProviderRateLimitResetError

    bank = await r.bank(f"n2-{kind}")

    async def submit():
        if kind == "key":
            return await r.submit_retain_items([{"content": "x", "document_id": "doc-1"}], bank)
        return await r.submit_consolidation(bank_id=bank)

    older = await submit()
    c = await r.claim(f"{kind}-w0")
    e = await r.start(f"{kind}-w0", c[0])
    await r.finish(f"{kind}-w0", c[0], e, ProviderRateLimitResetError(
        dt.datetime.now(dt.timezone.utc) + dt.timedelta(hours=1), "quota resets in an hour (repro)"))
    r.log(f"{rig.short(older)} deferred: {await r.status(older)}, next_retry_at in an hour")
    younger = await submit()

    state["worker"], state["reached"], state["go"] = f"{kind}-w1", asyncio.Event(), asyncio.Event()
    t1 = asyncio.create_task(r.claim(f"{kind}-w1"))
    await asyncio.wait_for(state["reached"].wait(), 30)
    await r.tick(older)
    got2 = await r.claim(f"{kind}-w2")
    state["go"].set()
    got1 = await t1
    rows = {"older": await r.row(older), "younger": await r.row(younger)}
    both = rows["older"]["status"] == "processing" and rows["younger"]["status"] == "processing"
    running = []
    for w, got in ((f"{kind}-w1", got1), (f"{kind}-w2", got2)):
        if got:
            running.append((w, got[0], await r.start(w, got[0])))
    concurrent = len(running) == 2 and all(not b.ended.is_set() for _, _, b in running)
    for w, t, b in running:
        await r.finish(w, t, b)
    return both and concurrent, {
        "processing_at_once": {k: {"status": v["status"], "worker": v["worker_id"]} for k, v in rows.items()},
        "bodies_running_at_once": len(running) if concurrent else 1,
    }


async def main(scratch):
    async with rig.Rig(scratch) as r:
        state = hold_claims(r)
        r.log("--- key arm (two retains of one document)")
        k_ok, k_obs = await arm(r, state, "key")
        r.log("--- bank arm (two scoped consolidations of one bank)")
        b_ok, b_obs = await arm(r, state, "bank")
    return rig.result(
        "N2", ["Q1n.KeySerial", "Q1cn.BankSerial", "Q1.KeySerial", "Q1c.BankSerial"], k_ok and b_ok, r,
        {"key": dict(k_obs, confirmed=k_ok), "bank": dict(b_obs, confirmed=b_ok)},
        "under READ COMMITTED the row T1 locked is still 'pending' to T2's NOT EXISTS subquery "
        "(engine/db/ops.py:91-255); being younger it does not block the older peer, so both claims commit",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
