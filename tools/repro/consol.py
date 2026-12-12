"""Rig of the consolidation repros (plan phase 4, P4.27k): the real 1.3.0 consolidation job on the queue rig.

The job runs as written (worker claim, `_handle_consolidation`, fetch, grouping, scope mutexes, recall, write
transaction, stamps, cancel checkpoint). The harness replaces three things, all by monkeypatch inside the `-I`
driver: the LLM call of a batch (`_consolidate_batch_with_llm`) answers the update or create the repro asks for,
after a barrier; embeddings are one constant unit vector, so recall shows every observation of the scope; and an
optional barrier holds a batch before its recall. Facts and the starting observation are SQL rows.
"""

import asyncio
import contextvars
import os
import sys
import uuid

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402

ENV = {
    "HINDSIGHT_API_CONSOLIDATION_LLM_BATCH_SIZE": "1",
    "HINDSIGHT_API_CONSOLIDATION_DEDUP_THRESHOLD": "1.0",
}


class Call:
    """One batch of one job: an optional hold before its recall, then its LLM call held until answered."""

    def __init__(self, job, fact):
        self.job, self.fact = job, fact
        self.at_read = asyncio.Event()
        self.read_go = asyncio.Event()
        self.at_llm = asyncio.Event()
        self.llm_go = asyncio.Event()
        self.done = asyncio.Event()
        self.answer = None
        self.pool = None
        self.result = None


class ConsolRig(rig.Rig):
    def __init__(self, scratch, parallelism=1, env=None):
        super().__init__(scratch, {**ENV, "HINDSIGHT_API_CONSOLIDATION_LLM_PARALLELISM": str(parallelism),
                                   **(env or {})})
        self.names: dict[str, str] = {}
        self.ids: dict[str, str] = {}
        self.calls: dict[tuple[str, str], Call] = {}
        self.hold_reads: set[tuple[str, str]] = set()
        self.job_of_op: dict[str, str] = {}
        self.tasks: dict[str, tuple] = {}

    def _patch_bodies(self):
        super()._patch_bodies()
        del self.engine._handle_consolidation
        from hindsight_api.engine.consolidation import consolidator as con
        from hindsight_api.engine.retain import embedding_utils

        dim = self.engine.embeddings.dimension
        unit = [1.0] + [0.0] * (dim - 1)

        async def constant_vectors(_backend, texts, *a, **k):
            return [list(unit) for _ in texts]

        embedding_utils.generate_embeddings_batch = constant_vectors
        self.unit_vector = "[" + ",".join(str(x) for x in unit) + "]"

        r = self
        original_batch = con._process_memory_batch
        original_job = con._run_consolidation_job
        job_var = contextvars.ContextVar("job", default=None)
        con_call_var = contextvars.ContextVar("call", default=None)

        async def run_job(memory_engine, bank_id, request_context, config, llm_config, operation_id=None, *a, **k):
            job_var.set(r.job_of_op.get(str(operation_id), str(operation_id)))
            return await original_job(memory_engine, bank_id, request_context, config, llm_config, operation_id,
                                      *a, **k)

        async def process_batch(*, memories, **k):
            job = job_var.get()
            fact = r.names.get(str(memories[0]["id"]), str(memories[0]["id"]))
            call = Call(job, fact)
            r.calls[(job, fact)] = call
            if (job, fact) in r.hold_reads:
                r.log(f"{job}/{fact}: held before its recall")
                call.at_read.set()
                await call.read_go.wait()
            k["memories"] = memories
            con_call_var.set(call)
            try:
                res = await original_batch(**k)
            finally:
                call.done.set()
            call.result = res
            r.log(f"{job}/{fact}: batch written ({res[0][0].get('action')}, deleted={res[1]}, failed={res[2]})")
            return res

        async def scripted_llm(*, memories, union_observations, **k):
            call = con_call_var.get()
            call.pool = {r.name(str(o.id)): sorted(r.name(str(s)) for s in (o.source_fact_ids or []))
                         for o in union_observations}
            r.log(f"{call.job}/{call.fact}: recall pool {fmt(call.pool)}; LLM call held")
            call.at_llm.set()
            await call.llm_go.wait()
            kind, target = call.answer
            fid = str(memories[0]["id"])
            text = f"{call.job} {call.fact} {kind} {target or ''}".strip()
            r.log(f"{call.job}/{call.fact}: LLM answers {kind} {target or ''}".rstrip())
            if kind == "update":
                return con._BatchLLMResult(updates=[con._UpdateAction(
                    observation_id=r.ids[target], text=text, source_fact_ids=[fid])], obs_count=len(union_observations))
            return con._BatchLLMResult(creates=[con._CreateAction(text=text, source_fact_ids=[fid])],
                                       obs_count=len(union_observations))

        con._run_consolidation_job = run_job
        con._process_memory_batch = process_batch
        con._consolidate_batch_with_llm = scripted_llm

    def name(self, uid):
        return self.names.get(uid) or uid[:8]

    def label(self, uid, name):
        self.names[uid] = name
        self.ids[name] = uid

    async def seed(self, bank, facts, observation_tags, mode):
        """Facts f1..fn (f1 consolidated, the source of observation o1), one document each.

        facts: list of (tags, observation_scopes) per fact; mode is the observation_scopes JSON of every fact
        when its entry gives none."""
        import json

        for i, (tags, scopes) in enumerate(facts, start=1):
            fid, doc = str(uuid.uuid4()), f"doc-{i}"
            self.label(fid, f"f{i}")
            await self.sql("INSERT INTO documents (id, bank_id, original_text) VALUES ($1, $2, $3)",
                           doc, bank, f"document {i}")
            await self.sql(
                "INSERT INTO memory_units (id, bank_id, document_id, text, fact_type, embedding, tags, "
                "observation_scopes, created_at, updated_at, consolidated_at) "
                "VALUES ($1, $2, $3, $4, 'world', $5::vector, $6, $7::jsonb, "
                "now() - make_interval(secs => $8), now() - make_interval(secs => $8), "
                "CASE WHEN $9 THEN now() END)",
                uuid.UUID(fid), bank, doc, f"fact {i}", self.unit_vector, list(tags),
                json.dumps(scopes if scopes is not None else mode), float(100 - i), i == 1)
        oid = str(uuid.uuid4())
        self.label(oid, "o1")
        await self.sql(
            "INSERT INTO memory_units (id, bank_id, text, fact_type, embedding, proof_count, source_memory_ids, tags, "
            "created_at, updated_at) VALUES ($1, $2, 'observation 1', 'observation', $3::vector, 1, $4, $5, "
            "now() - interval '99 seconds', now() - interval '99 seconds')",
            uuid.UUID(oid), bank, self.unit_vector, [uuid.UUID(self.ids["f1"])], list(observation_tags))
        self.log(f"seed: facts {', '.join(f'f{i} tags={sorted(t)}' for i, (t, _) in enumerate(facts, 1))}; "
                 f"o1 sources [f1] tags={sorted(observation_tags)}; f1 consolidated")

    async def run_job(self, job, worker, bank, scopes=None):
        """Submits a consolidation, claims it on `worker` and starts the real job in its executor."""
        op = await self.submit_consolidation(scopes=scopes, bank_id=bank)
        self.job_of_op[op] = job
        tasks = await self.claim(worker)
        if not tasks:
            raise RuntimeError(f"{job}: {worker} claimed nothing")
        p = self.pollers[worker]
        await p.execute_task(tasks[0])
        self.tasks[job] = (worker, tasks[0], op)
        return op

    async def job_done(self, job, timeout=60):
        worker, task, op = self.tasks[job]
        info = self.pollers[worker]._active_tasks.get(task.operation_id)
        if info is not None:
            await asyncio.wait_for(asyncio.shield(info.bg_task), timeout)
        self.log(f"{job} ended: {await self.status(op)}")

    async def call(self, job, fact, stage="llm", timeout=30):
        """Waits until the batch of `fact` in `job` reaches `stage` (read | llm | done)."""

        async def find():
            while (job, fact) not in self.calls:
                await asyncio.sleep(0.01)
            c = self.calls[(job, fact)]
            await {"read": c.at_read, "llm": c.at_llm, "done": c.done}[stage].wait()
            return c

        return await asyncio.wait_for(find(), timeout)

    async def answer(self, job, fact, kind, target=None, wait=True):
        c = await self.call(job, fact)
        c.answer = (kind, target)
        c.llm_go.set()
        if wait:
            await asyncio.wait_for(c.done.wait(), 30)
            await self.name_new_observations()
        return c

    async def release_read(self, job, fact):
        c = await self.call(job, fact, "read")
        c.read_go.set()
        return await self.call(job, fact)

    async def name_new_observations(self):
        rows = await self.sql("SELECT id FROM memory_units WHERE fact_type = 'observation' ORDER BY created_at, id")
        n = sum(1 for v in self.names.values() if v.startswith("o"))
        for row in rows:
            uid = str(row["id"])
            if uid not in self.names:
                n += 1
                self.label(uid, f"o{n}")

    async def state(self, bank):
        """Observations (sources) and facts (live, stamped) as names."""
        await self.name_new_observations()
        obs = await self.sql(
            "SELECT id, source_memory_ids, proof_count FROM memory_units WHERE bank_id = $1 AND fact_type = "
            "'observation' ORDER BY created_at, id", bank)
        facts = await self.sql(
            "SELECT id, consolidated_at IS NOT NULL AS stamped FROM memory_units WHERE bank_id = $1 AND fact_type "
            "<> 'observation'", bank)
        live = {self.name(str(f["id"])): f["stamped"] for f in facts}
        return {
            "observations": {self.name(str(o["id"])): {"sources": sorted(self.name(str(s)) for s in o["source_memory_ids"]),
                                                      "proof_count": o["proof_count"]} for o in obs},
            "facts": {n: ("stamped" if live[n] else "pending") if n in live else "deleted"
                      for n in sorted(k for k in self.ids if k.startswith("f"))},
        }

    def lost(self, st):
        """Stamped live facts that no observation cites (NoLostSource / NoOrphanStamp in the DB)."""
        cited = {s for o in st["observations"].values() for s in o["sources"]}
        return sorted(f for f, s in st["facts"].items() if s == "stamped" and f not in cited)

    def dangling(self, st):
        """Observation sources that name a deleted fact (NoDanglingSource)."""
        return sorted({s for o in st["observations"].values() for s in o["sources"] if st["facts"].get(s) == "deleted"})

    async def delete_document(self, bank, doc, hold_before_commit=False):
        """Starts delete_document as a task. With hold_before_commit its transaction waits after the second
        observation sweep (the one after the cascade); release with the returned event."""
        from hindsight_api.models import RequestContext

        e = self.engine
        reached, go = asyncio.Event(), asyncio.Event()
        if hold_before_commit:
            original = type(e)._delete_stale_observations_for_memories
            calls = []

            async def sweep(conn, bank_id, fact_ids):
                n = await original(e, conn, bank_id, fact_ids)
                calls.append(n)
                if len(calls) == 2:
                    self.log(f"delete {doc}: second sweep invalidated {n} observation(s); transaction held before commit")
                    reached.set()
                    await go.wait()
                return n

            e._delete_stale_observations_for_memories = sweep

        async def run():
            r = await e.delete_document(doc, bank, request_context=RequestContext(internal=True))
            self.log(f"delete {doc} committed: {r}")
            if hold_before_commit:
                del e._delete_stale_observations_for_memories
            return r

        task = asyncio.create_task(run())
        if hold_before_commit:
            done, _ = await asyncio.wait([task, asyncio.ensure_future(reached.wait())], timeout=30,
                                         return_when=asyncio.FIRST_COMPLETED)
            if task in done:
                task.result()
                raise RuntimeError("delete committed without reaching its hold")
        return task, go

    async def snapshot(self, bank, label):
        st = await self.state(bank)
        self.log(f"state {label}: {fmt({k: v['sources'] for k, v in st['observations'].items()})}, facts {st['facts']}")
        return st


def fmt(d):
    return "{" + ", ".join(f"{k}: [{', '.join(v)}]" for k, v in d.items()) + "}"
