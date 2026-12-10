"""F2 (Q2.KeySerialRunning, Q2b.BankSerialRunning): cancelling a running operation frees its key/bank slot.

Q2: two retains of one document; the first runs, is cancelled, and the second is claimed and runs while the
first body still runs. Q2b: the same with two scoped consolidations of one bank (the Hermes form).
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def key_arm(r):
    bank = await r.bank("f2-key")
    a = await r.submit_retain_items([{"content": "first", "document_id": "doc-1"}], bank)
    b = await r.submit_retain_items([{"content": "second", "document_id": "doc-1"}], bank)
    t1 = await r.claim("w1")
    ea = await r.start("w1", t1[0])
    blocked = await r.claim("w2")
    await r.cancel(a, bank)
    t2 = await r.claim("w2")
    eb = await r.start("w2", t2[0]) if t2 else None
    overlap = eb is not None and ea.started.is_set() and not ea.ended.is_set()
    rows = {"a": await r.row(a), "b": await r.row(b)}
    await r.finish("w2", t2[0], eb)
    await r.finish("w1", t1[0], ea)
    final = {"a": await r.status(a), "b": await r.status(b)}
    return overlap and not blocked, {
        "claim_while_a_runs": [x.operation_id for x in blocked],
        "rows_while_both_run": {k: {"status": v["status"], "worker": v["worker_id"]} for k, v in rows.items()},
        "final": final,
    }


async def bank_arm(r):
    bank = await r.bank("f2-bank")
    c1 = await r.submit_consolidation(bank_id=bank)
    t1 = await r.claim("w1b")
    e1 = await r.start("w1b", t1[0])
    c2 = await r.submit_consolidation(bank_id=bank)
    blocked = await r.claim("w2b")
    await r.cancel(c1, bank)
    t2 = await r.claim("w2b")
    e2 = await r.start("w2b", t2[0]) if t2 else None
    overlap = e2 is not None and not e1.ended.is_set()
    rows = {"c1": await r.row(c1), "c2": await r.row(c2)}
    await r.finish("w2b", t2[0], e2)
    await r.finish("w1b", t1[0], e1)
    final = {"c1": await r.status(c1), "c2": await r.status(c2)}
    return overlap and not blocked, {
        "claim_while_c1_runs": [x.operation_id for x in blocked],
        "rows_while_both_run": {k: {"status": v["status"], "worker": v["worker_id"]} for k, v in rows.items()},
        "final": final,
    }


async def main(scratch):
    async with rig.Rig(scratch) as r:
        key_ok, key_obs = await key_arm(r)
        r.log("--- bank arm")
        bank_ok, bank_obs = await bank_arm(r)
    return rig.result(
        "F2", ["Q2.KeySerialRunning", "Q2b.BankSerialRunning"], key_ok and bank_ok, r,
        {"Q2": dict(key_obs, confirmed=key_ok), "Q2b": dict(bank_obs, confirmed=bank_ok)},
        "the peer is not claimable while the first runs; after cancel_operation flips the running row to "
        "'cancelled' the predicates no longer see a 'processing' peer, the peer is claimed and both bodies run "
        "at once; the cancelled body keeps running to its end (its completion write skips the cancelled row)",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
