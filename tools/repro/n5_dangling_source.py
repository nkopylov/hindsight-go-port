"""N5, FC4-23 (K3d.NoDanglingSource): a lost source plus a delete leaves a dangling source.

1.3.3 (9965684c9) lets a scope find and rewrite only its own observations, so the overlapping groups of one job no
longer share o1 (k1_lost_source is not reproducible). The lost source comes from two jobs of one bank instead
(k4_two_jobs, FC4-2 + FC4-11): facts f2, f3, f4 pending under `shared`, o1 (untagged; source f1), parallelism 1.
J1's f2 batch is held before its recall and J1 is cancelled; J2 is claimed and fetches the same facts. J2/f2 writes
o1 = [f1, f2]; J1/f2 recalls [f1, f2]; J2/f3 writes [f1, f2, f3]; J2/f4 recalls [f1, f2, f3]; J1/f2 writes its
snapshot plus f2, which drops f3. delete_document(doc-3) then finds no observation that cites f3 and leaves o1. J2/f4
writes its snapshot plus itself: o1 = [f1, f2, f3, f4], and f3 is deleted. Overlap arm (the TLC trace): J2/f4 writes
while the delete is held after its second sweep, before its commit. Serial arm: the delete commits first. Control,
one job: nothing was dropped, the delete finds o1, removes it and requeues f1 and f2 (which the job's next fetches
take), and f4's update is skipped.
"""

import asyncio
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import consol  # noqa: E402
import rig  # noqa: E402

FACTS = [(set(), "shared")] * 4


async def arm(scratch, name, overlap):
    async with consol.ConsolRig(scratch, parallelism=1) as r:
        bank = await r.bank(f"n5-{name}")
        await r.seed(bank, FACTS, set(), "shared")
        r.hold_reads.add(("J1", "f2"))
        j1 = await r.run_job("J1", "w1", bank)
        await r.call("J1", "f2", "read")
        await r.cancel(j1, bank)
        await r.run_job("J2", "w2", bank)
        await r.answer("J2", "f2", "update", "o1")
        pools = {"J1/f2": (await r.release_read("J1", "f2")).pool}
        await r.answer("J2", "f3", "update", "o1")
        pools["J2/f4"] = (await r.call("J2", "f4")).pool
        await r.answer("J1", "f2", "update", "o1")
        await r.job_done("J1")
        dropped = await r.snapshot(bank, "after J1/f2")
        task, go = await r.delete_document(bank, "doc-3", hold_before_commit=overlap)
        if not overlap:
            await task
        await r.answer("J2", "f4", "update", "o1")
        written_before_commit = not task.done()
        go.set()
        await asyncio.wait_for(task, 30)
        await r.job_done("J2")
        final = await r.snapshot(bank, "final")
        ok = (dropped["observations"]["o1"]["sources"] == ["f1", "f2"] and r.dangling(final) == ["f3"]
              and written_before_commit == overlap)
        return ok, {"recall_pools": pools, "before_delete": dropped, "f4_written_before_delete_commit":
                    written_before_commit, "final": final, "dangling_sources": r.dangling(final)}, list(r.trace)


async def control(scratch):
    async with consol.ConsolRig(scratch, parallelism=1) as r:
        bank = await r.bank("n5-control")
        await r.seed(bank, FACTS, set(), "shared")
        await r.run_job("J1", "w1", bank)
        await r.answer("J1", "f2", "update", "o1")
        await r.answer("J1", "f3", "update", "o1")
        first_f2 = r.calls[("J1", "f2")]
        pool = (await r.call("J1", "f4")).pool
        task, _ = await r.delete_document(bank, "doc-3")
        await task
        mid = await r.snapshot(bank, "after delete doc-3")
        await r.answer("J1", "f4", "update", "o1")
        await r.answer("J1", "f1", "create")
        while r.calls[("J1", "f2")] is first_f2:
            await asyncio.sleep(0.01)
        await r.answer("J1", "f2", "update", "o2")
        await r.job_done("J1")
        final = await r.snapshot(bank, "final")
        ok = pool == {"o1": ["f1", "f2", "f3"]} and "o1" not in mid["observations"] and not r.dangling(final)
        return ok, {"recall_pools": {"J1/f4": pool}, "after_delete": mid, "final": final,
                    "dangling_sources": r.dangling(final)}, list(r.trace)


async def main(scratch):
    o_ok, o, to = await arm(scratch, "overlap", True)
    s_ok, s, ts = await arm(scratch, "serial", False)
    c_ok, c, tc = await control(scratch)
    res = rig.result(
        "N5", ["K3d.NoDanglingSource"], o_ok and s_ok and c_ok, None,
        {"overlap": dict(o, confirmed=o_ok), "serial": dict(s, confirmed=s_ok),
         "control (one job)": dict(c, holds=c_ok)},
        "the sweeps of delete_document look for observations that cite the document's facts now "
        "and o1 has lost f3 to the cancelled job's stale write; the update then writes the recalled "
        "sources unchecked (only the batch's own facts go through the liveness filter)",
    )
    res["steps"] = ["--- overlap"] + to + ["--- serial"] + ts + ["--- control (one job)"] + tc
    return res


if __name__ == "__main__":
    sys.exit(rig.run(main))
