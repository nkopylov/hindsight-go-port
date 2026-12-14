"""06 §5.2 item 2, FC4-2 + FC4-11 (K4.NoDuplicateCreate, K4.NoLostSource): two consolidation jobs of one bank.

Facts f2, f3 pending under `shared` (one untagged scope), o1 with source f1, parallelism 1. J1 is cancelled while
its first batch (f2) is in flight: the bank slot is free (F2), J2 is claimed and fetches the same pending facts,
because J1 has not stamped f2 yet. The cancelled J1 still writes that batch before its checkpoint stops it.
Duplicate arm: both jobs answer "create" for f2. Lost arm: J2 creates o2 from f2; J1's f2 batch recalls o2 = [f2];
J2 updates o2 with f3; J1 then writes its snapshot plus f2, which drops f3.
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import consol  # noqa: E402
import rig  # noqa: E402

FACTS = [(set(), "shared"), (set(), "shared"), (set(), "shared")]


async def start_two_jobs(r, bank, hold_j1_read):
    await r.seed(bank, FACTS, set(), "shared")
    if hold_j1_read:
        r.hold_reads.add(("J1", "f2"))
    j1 = await r.run_job("J1", "w1", bank)
    await r.call("J1", "f2", "read" if hold_j1_read else "llm")
    blocked = await r.claim("w2")
    await r.cancel(j1, bank)
    await r.run_job("J2", "w2", bank)
    return j1, blocked


async def duplicate_arm(scratch):
    async with consol.ConsolRig(scratch, parallelism=1) as r:
        bank = await r.bank("k4-dup")
        _, blocked = await start_two_jobs(r, bank, False)
        p1 = (await r.call("J1", "f2")).pool
        p2 = (await r.call("J2", "f2")).pool
        await r.answer("J2", "f2", "create")
        await r.answer("J1", "f2", "create")
        await r.job_done("J1")
        await r.answer("J2", "f3", "update", "o2")
        await r.job_done("J2")
        final = await r.snapshot(bank, "final")
        seeded_by_f2 = sorted(o for o, v in final["observations"].items() if v["sources"][:1] == ["f2"])
        ok = not blocked and len(seeded_by_f2) == 2
        return ok, {"claim_while_j1_runs": [t.operation_id for t in blocked], "pools": {"J1/f2": p1, "J2/f2": p2},
                    "final": final, "observations_seeded_by_f2": seeded_by_f2}, list(r.trace)


async def lost_arm(scratch):
    async with consol.ConsolRig(scratch, parallelism=1) as r:
        bank = await r.bank("k4-lost")
        await start_two_jobs(r, bank, True)
        await r.answer("J2", "f2", "create")
        await r.snapshot(bank, "after J2/f2")
        p_j2f3 = (await r.call("J2", "f3")).pool
        p_j1f2 = (await r.release_read("J1", "f2")).pool
        await r.answer("J2", "f3", "update", "o2")
        mid = await r.snapshot(bank, "after J2/f3")
        await r.answer("J1", "f2", "update", "o2")
        await r.job_done("J1")
        await r.job_done("J2")
        final = await r.snapshot(bank, "final")
        lost = r.lost(final)
        ok = lost == ["f3"] and not r.lost(mid) and p_j1f2.get("o2") == ["f2"]
        return ok, {"pools": {"J2/f3": p_j2f3, "J1/f2": p_j1f2}, "after_J2_f3": mid, "final": final,
                    "lost_sources": lost}, list(r.trace)


async def main(scratch):
    d_ok, d, td = await duplicate_arm(scratch)
    l_ok, lo, tl = await lost_arm(scratch)
    res = rig.result(
        "K4-two-jobs", ["K4.NoDuplicateCreate", "K4.NoLostSource"], d_ok and l_ok, None,
        {"NoDuplicateCreate": dict(d, confirmed=d_ok), "NoLostSource": dict(lo, confirmed=l_ok)},
        "cancel_operation frees the bank slot while the cancelled job's batch is in flight (F2); the second job "
        "fetches the facts the first has not stamped yet; the first stops only at its checkpoint after the "
        "batch's write (consolidator.py:2276), and that write builds sources from its recall snapshot",
    )
    res["steps"] = ["--- duplicate create"] + td + ["--- lost source"] + tl
    return res


if __name__ == "__main__":
    sys.exit(rig.run(main))
