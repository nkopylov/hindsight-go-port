"""N4, FC4-22 (K5n.NoOrphanStamp): an update skipped because its observation is gone still stamps its fact.

Facts f1 (doc-1, the only source of o1) and f2 (doc-2, pending) under `shared`. The job's f2 batch recalls o1 and its
LLM call is held; delete_document(doc-1) commits: f1 goes, and the sweep deletes o1, whose sources are all gone. The
LLM answers "update o1"; inside the write transaction the observation is gone (lock_observation_tags answers None),
the update is skipped, and mark_consolidated still stamps f2: f2 is consolidated, live and in no observation, and
no later fetch picks it up. Control: the same with "create" keeps f2 cited.
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import consol  # noqa: E402
import rig  # noqa: E402

FACTS = [(set(), "shared"), (set(), "shared")]


async def arm(scratch, kind):
    async with consol.ConsolRig(scratch, parallelism=1) as r:
        bank = await r.bank(f"n4-{kind}")
        await r.seed(bank, FACTS, set(), "shared")
        await r.run_job("J1", "w1", bank)
        pool = (await r.call("J1", "f2")).pool
        task, _ = await r.delete_document(bank, "doc-1")
        await task
        mid = await r.snapshot(bank, "after delete doc-1")
        c = await r.answer("J1", "f2", kind, "o1" if kind == "update" else None)
        await r.job_done("J1")
        final = await r.snapshot(bank, "final")
        pending = await r.sql(
            "SELECT count(*) AS n FROM memory_units WHERE bank_id = $1 AND fact_type <> 'observation' "
            "AND consolidated_at IS NULL AND consolidation_failed_at IS NULL", bank)
        return {"pool": pool, "after_delete": mid, "batch_result": c.result[0][0], "final": final,
                "orphan_stamped": r.lost(final), "pending_facts_left": pending[0]["n"]}, list(r.trace)


async def main(scratch):
    obs, t = await arm(scratch, "update")
    ctl, tc = await arm(scratch, "create")
    ok = (obs["orphan_stamped"] == ["f2"] and "o1" not in obs["after_delete"]["observations"]
          and obs["batch_result"].get("action") == "skipped" and obs["pending_facts_left"] == 0
          and not ctl["orphan_stamped"])
    res = rig.result(
        "N4", ["K5n.NoOrphanStamp"], ok, None,
        {"update": dict(obs, confirmed=ok), "control (create)": ctl},
        "_apply_update_action returns None when lock_observation_tags finds no row (consolidator.py:3468-3472), "
        "and the batch's mark_consolidated(stamp_ids) runs regardless (consolidator.py:3254-3262)",
    )
    res["steps"] = ["--- update"] + t + ["--- control (create)"] + tc
    return res


if __name__ == "__main__":
    sys.exit(rig.run(main))
