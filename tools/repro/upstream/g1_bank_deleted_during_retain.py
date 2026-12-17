"""G1: a bank deleted while its retain waits on the LLM ends with the retain's rows stored under the deleted bank.

The real retain runs (mock LLM, constant embeddings). The fact-extraction LLM call is held; DELETE of the bank
commits; the call is released; the retain completes and writes documents, chunks, units and entities with no
bank row behind them.
"""

import asyncio
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402

TABLES = ["documents", "chunks", "memory_units", "entities"]


class RetainRig(rig.Rig):
    def _patch_bodies(self):
        super()._patch_bodies()
        del self.engine._handle_batch_retain
        from hindsight_api.engine.retain import embedding_utils

        dim = self.engine.embeddings.dimension

        async def constant_vectors(_backend, texts, *a, **k):
            return [[1.0] + [0.0] * (dim - 1) for _ in texts]

        embedding_utils.generate_embeddings_batch = constant_vectors


async def counts(r, bank):
    out = {}
    for t in TABLES:
        out[t] = (await r.sql(f"SELECT count(*) AS n FROM {t} WHERE bank_id = $1", bank))[0]["n"]
    out["banks"] = (await r.sql("SELECT count(*) AS n FROM banks WHERE bank_id = $1", bank))[0]["n"]
    return out


async def main(scratch):
    from hindsight_api.engine.providers.mock_llm import MockLLM
    from hindsight_api.models import RequestContext

    at_llm, go = asyncio.Event(), asyncio.Event()
    original = MockLLM.call

    async def held_call(self, *a, **k):
        if not go.is_set():
            at_llm.set()
            await go.wait()
        return await original(self, *a, **k)

    MockLLM.call = held_call
    async with RetainRig(scratch) as r:
        bank = await r.bank("g1")
        child = await r.submit_retain_items(
            [{"content": "Alice moved to Berlin in 2024 and works at Acme as an engineer.", "document_id": "doc-1"}],
            bank)
        t = await r.claim("w1")
        await r.pollers["w1"].execute_task(t[0])
        await asyncio.wait_for(at_llm.wait(), 60)
        r.log("retain is inside its LLM call")
        await r.engine.delete_bank(bank, request_context=RequestContext(internal=True))
        after_delete = await counts(r, bank)
        r.log(f"DELETE bank committed: {after_delete}")
        go.set()
        info = r.pollers["w1"]._active_tasks.get(t[0].operation_id)
        if info is not None:
            await asyncio.wait_for(asyncio.shield(info.bg_task), 120)
        final = await counts(r, bank)
        status = await r.status(child)
        r.log(f"retain ended: {status}; rows under the deleted bank: {final}")
        await r.bank("g1")
        docs = await r.engine.list_documents(bank, request_context=RequestContext(internal=True))
        listed = [d.get("id") for d in (docs.get("items") or docs.get("documents") or [])] if isinstance(docs, dict) else docs
        r.log(f"bank g1 created again; list_documents: {listed}")
    ok = final["banks"] == 0 and final["memory_units"] > 0
    return rig.result("G1", [], ok, r, {"after_delete": after_delete, "final": final, "retain_status": status,
                                              "documents_listed_after_recreate": listed},
                      "the retain checks the bank once, before extraction; the tables it writes have no FK to banks")


if __name__ == "__main__":
    sys.exit(rig.run(main))
