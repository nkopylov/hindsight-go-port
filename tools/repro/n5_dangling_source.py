"""N5, FC4-23 (K3d.NoDanglingSource): a lost source plus a delete leaves a dangling source.

Combined mode, tags [a], [a,b], [b] (f2, f3, f4), parallelism 4, o1 (tags a, b; source f1) in every recall. f4 recalls
o1 = [f1]; f2 writes [f1, f2]; f3 recalls [f1, f2]; f4 writes [f1, f4], which drops f2 (FC4-11). delete_document(doc-2)
then finds no observation that cites f2 and leaves o1. f3 writes its snapshot plus itself: o1 = [f1, f2, f3], and f2
is deleted. Overlap arm (the TLC trace): f3 writes while the delete is held after its second sweep, before its
commit. Serial arm: the delete commits first. Control, parallelism 1: nothing was dropped, the delete finds o1,
removes it and requeues f1 (which the job's next fetch takes), and f3's update is skipped.
"""

import asyncio
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import consol  # noqa: E402
import rig  # noqa: E402

FACTS = [({"a", "b"}, None), ({"a"}, None), ({"a", "b"}, None), ({"b"}, None)]


async def arm(scratch, name, overlap):
    async with consol.ConsolRig(scratch, parallelism=4) as r:
        bank = await r.bank(f"n5-{name}")
        await r.seed(bank, FACTS, {"a", "b"}, "combined")
        r.hold_reads.add(("J1", "f3"))
        await r.run_job("J1", "w1", bank)
        pools = {"f4": (await r.call("J1", "f4")).pool}
        await r.answer("J1", "f2", "update", "o1")
        await r.snapshot(bank, "after f2")
        pools["f3"] = (await r.release_read("J1", "f3")).pool
        await r.answer("J1", "f4", "update", "o1")
        dropped = await r.snapshot(bank, "after f4")
        task, go = await r.delete_document(bank, "doc-2", hold_before_commit=overlap)
        if not overlap:
            await task
        await r.answer("J1", "f3", "update", "o1")
        written_before_commit = not task.done()
        go.set()
        await asyncio.wait_for(task, 30)
        await r.job_done("J1")
        final = await r.snapshot(bank, "final")
        ok = (dropped["observations"]["o1"]["sources"] == ["f1", "f4"] and r.dangling(final) == ["f2"]
              and written_before_commit == overlap)
        return ok, {"recall_pools": pools, "before_delete": dropped, "f3_written_before_delete_commit":
                    written_before_commit, "final": final, "dangling_sources": r.dangling(final)}, list(r.trace)


async def control(scratch):
    async with consol.ConsolRig(scratch, parallelism=1) as r:
        bank = await r.bank("n5-control")
        await r.seed(bank, FACTS, {"a", "b"}, "combined")
        await r.run_job("J1", "w1", bank)
        await r.answer("J1", "f2", "update", "o1")
        pool = (await r.call("J1", "f3")).pool
        task, _ = await r.delete_document(bank, "doc-2")
        await task
        mid = await r.snapshot(bank, "after delete doc-2")
        await r.answer("J1", "f3", "update", "o1")
        await r.answer("J1", "f4", "create")
        await r.answer("J1", "f1", "create")
        await r.job_done("J1")
        final = await r.snapshot(bank, "final")
        ok = pool == {"o1": ["f1", "f2"]} and "o1" not in mid["observations"] and not r.dangling(final)
        return ok, {"recall_pools": {"f3": pool}, "after_delete": mid, "final": final,
                    "dangling_sources": r.dangling(final)}, list(r.trace)


async def main(scratch):
    o_ok, o, to = await arm(scratch, "overlap", True)
    s_ok, s, ts = await arm(scratch, "serial", False)
    c_ok, c, tc = await control(scratch)
    res = rig.result(
        "N5", ["K3d.NoDanglingSource"], o_ok and s_ok and c_ok, None,
        {"overlap": dict(o, confirmed=o_ok), "serial": dict(s, confirmed=s_ok),
         "control (parallelism 1)": dict(c, holds=c_ok)},
        "the sweeps of delete_document look for observations that cite the document's facts now "
        "(memory_engine.py:11864-11866, 11911-11912) and o1 has lost f2; the update then writes the recalled "
        "sources unchecked (consolidator.py:3484-3485: only the batch's own facts go through the liveness filter)",
    )
    res["steps"] = ["--- overlap"] + to + ["--- serial"] + ts + ["--- control (parallelism 1)"] + tc
    return res


if __name__ == "__main__":
    sys.exit(rig.run(main))
