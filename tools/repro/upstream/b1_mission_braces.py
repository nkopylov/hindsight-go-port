"""B1: a bank's observations_mission with nested JSON makes every consolidation of that bank fail.

The real consolidation job runs (claim, fetch, recall, prompt build); embeddings are constant (consol rig). The
prompt build raises before any LLM call, so no LLM is needed.
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import consol  # noqa: E402
import rig  # noqa: E402

MISSION = 'Keep one observation per record, shaped like {"user": {"prefs": {"theme": "dark"}}}'


async def main(scratch):
    from hindsight_api.engine.consolidation import consolidator as con
    from hindsight_api.models import RequestContext

    real_llm_step = con._consolidate_batch_with_llm
    async with consol.ConsolRig(scratch, parallelism=1) as r:
        con._consolidate_batch_with_llm = real_llm_step
        bank = await r.bank("b1")
        await r.engine.update_bank_config(bank, {"observations_mission": MISSION},
                                          request_context=RequestContext(internal=True))
        await r.seed(bank, [(set(), "shared"), (set(), "shared")], set(), "shared")
        op = await r.run_job("J1", "w1", bank)
        await r.job_done("J1")
        row = await r.row(op)
        facts = await r.sql(
            "SELECT count(*) FILTER (WHERE consolidated_at IS NULL AND consolidation_failed_at IS NULL) AS pending "
            "FROM memory_units WHERE bank_id = $1 AND fact_type <> 'observation'", bank)
    ok = row["status"] == "pending" and "Single '}'" in (row["error_message"] or "")
    return rig.result(
        "B1", [], ok, r,
        {"mission": MISSION, "operation": {k: str(v) for k, v in row.items()}, "pending_facts": facts[0]["pending"]},
        "build_consolidation_input formats a template that contains the escaped mission; escape_for_prompt leaves "
        "'}}}' as is, so str.format raises ValueError and the job is scheduled for another retry",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
