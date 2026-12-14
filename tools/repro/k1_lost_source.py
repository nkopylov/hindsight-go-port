"""06 §5.2 item 1, FC4-11 (K1.NoLostSource, K3.NoLostSource): parallel groups of one job drop each other's sources.

K1: explicit scopes [["a"]] (f2) and [["a","b"]] (f3), parallelism 2. K3: combined mode, tags [a], [a,b], [b]
(f2, f3, f4), parallelism 4, the prod seed form. Observation o1 (tags a, b; source f1) is in every group's recall.
The groups write disjoint scopes, so they take different scope mutexes and run at once; each recalls o1 with sources
[f1] before any of them writes. Each update then writes the recalled sources plus its own fact: the last write wins
and the earlier facts stay stamped in no observation. Control K2: K1 at parallelism 1 keeps every source.
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import consol  # noqa: E402
import rig  # noqa: E402


async def arm(scratch, name, parallelism, facts, order):
    async with consol.ConsolRig(scratch, parallelism=parallelism) as r:
        bank = await r.bank(f"k-{name.lower()}")
        await r.seed(bank, facts, {"a", "b"}, "combined")
        await r.run_job("J1", "w1", bank)
        concurrent = parallelism > 1
        pools = {f: (await r.call("J1", f)).pool for f in order} if concurrent else {}
        states = []
        for f in order:
            if not concurrent:
                pools[f] = (await r.call("J1", f)).pool
            await r.answer("J1", f, "update", "o1")
            states.append(await r.snapshot(bank, f"after {f}"))
        await r.job_done("J1")
        final = await r.snapshot(bank, "final")
        lost = r.lost(final)
        violated_at = next((i for i, s in enumerate(states) if r.lost(s)), None)
        stale = all(p == {"o1": ["f1"]} for p in pools.values())
        ok = bool(lost) and stale if concurrent else not lost and violated_at is None
        return ok, {
            "recall_pools": pools,
            "first_violation_after": order[violated_at] if violated_at is not None else None,
            "final": final,
            "lost_sources": lost,
        }, list(r.trace)


async def main(scratch):
    k1_ok, k1, t1 = await arm(scratch, "K1", 2, [({"a", "b"}, None), ({"a"}, [["a"]]), ({"a", "b"}, [["a", "b"]])],
                              ["f2", "f3"])
    k3_ok, k3, t3 = await arm(scratch, "K3", 4, [({"a", "b"}, None), ({"a"}, None), ({"a", "b"}, None), ({"b"}, None)],
                              ["f2", "f3", "f4"])
    k2_ok, k2, t2 = await arm(scratch, "K2", 1, [({"a", "b"}, None), ({"a"}, [["a"]]), ({"a", "b"}, [["a", "b"]])],
                              ["f2", "f3"])
    res = rig.result(
        "lost-source", ["K1.NoLostSource", "K3.NoLostSource"], k1_ok and k3_ok and k2_ok, None,
        {"K1": dict(k1, confirmed=k1_ok), "K3": dict(k3, confirmed=k3_ok),
         "K2 (control, parallelism 1: holds)": dict(k2, holds=k2_ok)},
        "each update writes the recall snapshot's sources plus its own fact (consolidator.py:3484-3485 "
        "merges model.source_fact_ids, read before the LLM call, not the row locked in the write); groups of "
        "disjoint write scopes hold different scope mutexes, so their snapshots predate each other's writes",
    )
    res["steps"] = ["--- K1"] + t1 + ["--- K3"] + t3 + ["--- K2 (control)"] + t2
    return res


if __name__ == "__main__":
    sys.exit(rig.run(main))
