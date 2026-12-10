"""Python side of the consolidation batch driver (plan P4.20).

The engine driver of tools/pyoracle/drivers/retain.py plus two ops on the database state a snapshot
step loaded: consolidation_prepare_batch runs consolidator._process_memory_batch for the given facts
up to its write transaction and answers what the batch prepared (P4.20);
consolidation_process_batch runs it whole and answers its per-fact results (P4.21). Steps files name it with
"py_driver": "tools/oracle/consolidation_driver.py".
"""

import asyncio
import os
import sys
import uuid

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "pyoracle", "drivers"))

import retain  # noqa: E402


class _Prepared(Exception):
    """Raised where the batch leaves its connection-free half."""


def _iso(v):
    return v.isoformat() if v is not None else None


def _dedup(o):
    if o is None:
        return None
    return {"best_id": o.best_id or "", "best_text": o.best_text, "merged_text": o.merged_text,
            "should_merge": o.should_merge}


def _bounds(b):
    return {"event_date": _iso(b.event_date), "occurred_start": _iso(b.occurred_start),
            "occurred_end": _iso(b.occurred_end), "mentioned_at": _iso(b.mentioned_at)}


def _prepared(f):
    llm = f["llm_result"]
    return {
        "fact_tags": list(f["fact_tags"]),
        "max_obs": f["max_obs"],
        "remaining_observation_slots": f["remaining_observation_slots"],
        "pool": [str(o.id) for o in f["union_observations"]],
        "llm": {
            "failed": llm.failed,
            "failed_attempts": llm.failed_attempts,
            "obs_count": llm.obs_count,
            "prompt_chars": llm.prompt_chars,
            "creates": [{"text": c.text, "source_fact_ids": list(c.source_fact_ids), "reason": c.reason} for c in llm.creates],
            "updates": [{"observation_id": u.observation_id, "text": u.text, "source_fact_ids": list(u.source_fact_ids),
                         "reason": u.reason} for u in llm.updates],
            "deletes": [{"observation_id": d.observation_id, "merged_into": d.merged_into, "reason": d.reason}
                        for d in llm.deletes],
            "skips": [s.fact_id for s in llm.skips],
        },
        "honored_skips": sorted(f["honored_skips"]),
        "dedup_enabled": f["dedup_enabled"],
        "deletes": [{"observation_id": d.observation_id, "is_merge": d.is_merge, "merged_into": d.merged_into}
                    for d in f["prepared_deletes"]],
        "updates": [{"observation_id": p.update.observation_id, "text": p.update.text,
                     "source_memory_ids": [str(i) for i in p.source_memory_ids],
                     "source_fact_tags": list(p.source_fact_tags), "bounds": _bounds(p.source_bounds),
                     "embedding": p.embedding_str, "dedup": _dedup(p.dedup)} for p in f["prepared_updates"]],
        "creates": [{"text": p.text, "source_memory_ids": [str(i) for i in p.source_memory_ids],
                     "source_fact_tags": list(p.source_fact_tags), "bounds": _bounds(_temporal_bounds(p.agg)),
                     "embedding": p.embedding_str, "dedup": _dedup(p.dedup)} for p in f["prepared_creates"]],
    }


def _temporal_bounds(agg):
    from hindsight_api.engine.consolidation.consolidator import _TemporalBounds

    return _TemporalBounds.of(agg)


class Driver(retain.Driver):
    async def op_consolidation_prepare_batch(self, bank_id, memories, obs_tags_override=None,
                                             mark_consolidated_ids=None):
        from hindsight_api.engine.consolidation import consolidator as C

        e = self.engine
        await e._authenticate_tenant(self.rc)
        config = await self.bank_config(bank_id)
        llm_config = e._consolidation_llm_config.with_config(config, bank_id=bank_id, operation="consolidation")
        mems = [dict(m, id=uuid.UUID(m["id"])) for m in memories]
        hook = e._validator_with_hook

        def stop(name):
            if name == "filter_consolidation_actions":
                raise _Prepared
            return hook(name)

        e._validator_with_hook = stop
        try:
            await C._process_memory_batch(
                pool=e._backend, memory_engine=e, llm_config=llm_config, bank_id=bank_id, memories=mems,
                request_context=self.rc, config=config, obs_tags_override=obs_tags_override,
                mark_consolidated_ids=[uuid.UUID(i) for i in mark_consolidated_ids] if mark_consolidated_ids else None,
            )
        except _Prepared as exc:
            tb = exc.__traceback__
            while tb is not None and tb.tb_frame.f_code is not C._process_memory_batch.__code__:
                tb = tb.tb_next
            return _prepared(tb.tb_frame.f_locals)
        finally:
            del e._validator_with_hook
        raise RuntimeError("the batch returned before its write transaction")

    async def op_consolidation_process_batch(self, bank_id, memories, obs_tags_override=None,
                                             mark_consolidated_ids=None):
        from hindsight_api.engine.consolidation import consolidator as C

        e = self.engine
        await e._authenticate_tenant(self.rc)
        config = await self.bank_config(bank_id)
        llm_config = e._consolidation_llm_config.with_config(config, bank_id=bank_id, operation="consolidation")
        mems = [dict(m, id=uuid.UUID(m["id"])) for m in memories]
        results, deleted, failed = await C._process_memory_batch(
            pool=e._backend, memory_engine=e, llm_config=llm_config, bank_id=bank_id, memories=mems,
            request_context=self.rc, config=config, obs_tags_override=obs_tags_override,
            mark_consolidated_ids=[uuid.UUID(i) for i in mark_consolidated_ids] if mark_consolidated_ids else None,
        )
        return {"results": results, "deleted": deleted, "failed": failed}


if __name__ == "__main__":
    retain.Driver = Driver
    sys.exit(asyncio.run(retain.main()))
