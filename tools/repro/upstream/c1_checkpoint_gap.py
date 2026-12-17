"""C1: a retain process killed between its unit commit and the facts_committed checkpoint completes on retry
with units that have no semantic links.

Driver (no argument): starts Postgres, runs phase A and phase B in fresh interpreters, prints the result.
Phase A: worker w1 claims a retain and runs it for real (mock LLM, constant embeddings); the process exits
(os._exit) when the checkpoint is about to be written, after the units committed.
Phase B: worker w1 starts again: startup recovery re-queues the row, w1 claims and runs it, it completes.
Control: phase B alone on a second bank, no kill.
"""

import asyncio
import json
import os
import subprocess
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402

BANK = "c1"


def engine_env(url):
    os.environ.update(rig.BASE_ENV)
    os.environ["HINDSIGHT_API_DATABASE_URL"] = url


async def start_engine(url):
    engine_env(url)
    from hindsight_api.config import clear_config_cache
    from hindsight_api.engine.memory_engine import MemoryEngine

    clear_config_cache()
    from hindsight_api.engine.retain import embedding_utils

    e = MemoryEngine(run_migrations=True)
    await e.initialize()
    dim = e.embeddings.dimension

    async def constant_vectors(_backend, texts, *a, **k):
        return [[1.0] + [0.0] * (dim - 1) for _ in texts]

    embedding_utils.generate_embeddings_batch = constant_vectors
    return e


def poller(e, worker_id):
    from hindsight_api.worker.poller import WorkerPoller

    return WorkerPoller(backend=e._require_backend(), worker_id=worker_id, executor=e.execute_task,
                        poll_interval_ms=50, tenant_extension=e._tenant_extension, max_slots=2,
                        slot_reservations={}, max_retries=3)


async def run_one(p, op_id):
    for _ in range(100):
        tasks = await p.claim_batch()
        if tasks:
            break
        await asyncio.sleep(0.05)
    await p.execute_task(tasks[0])
    info = p._active_tasks.get(tasks[0].operation_id)
    if info is not None:
        await asyncio.wait_for(asyncio.shield(info.bg_task), 120)


async def phase_a(url, bank):
    engine_env(url)
    from hindsight_api.engine.retain import orchestrator
    from hindsight_api.models import RequestContext

    e = await start_engine(url)

    async def die(*a, **k):
        os._exit(17)

    orchestrator._persist_facts_committed_checkpoint = die
    await e.ensure_bank_profile(bank, request_context=RequestContext(internal=True))
    r = await e.submit_async_retain(bank, [{"content": "Alice moved to Berlin in 2024 and works at Acme as an "
                                            "engineer. Bob is her manager.", "document_id": "doc-1"}],
                                    request_context=RequestContext(internal=True))
    await run_one(poller(e, "w1"), r["operation_id"])
    print("phase A was not killed", file=sys.stderr)


async def phase_b(url, bank, fresh):
    engine_env(url)
    import datetime as dt

    from hindsight_api.engine.db_utils import acquire_with_retry
    from hindsight_api.models import RequestContext

    e = await start_engine(url)
    p = poller(e, "w1")
    if fresh:
        await e.ensure_bank_profile(bank, request_context=RequestContext(internal=True))
        await e.submit_async_retain(bank, [{"content": "Alice moved to Berlin in 2024 and works at Acme as an "
                                            "engineer. Bob is her manager.", "document_id": "doc-1"}],
                                    request_context=RequestContext(internal=True))
    else:
        await p._run_recovery(dt.datetime.now(dt.timezone.utc))
    await run_one(p, None)
    async with acquire_with_retry(e._require_backend()) as conn:
        units = await conn.fetchval("SELECT count(*) FROM memory_units WHERE bank_id = $1", bank)
        sem = await conn.fetchval(
            "SELECT count(*) FROM memory_links l JOIN memory_units u ON u.id = l.from_unit_id "
            "WHERE u.bank_id = $1 AND l.link_type = 'semantic'", bank)
        units_without = await conn.fetchval(
            "SELECT count(*) FROM memory_units u WHERE u.bank_id = $1 AND NOT EXISTS (SELECT 1 FROM memory_links l "
            "WHERE l.from_unit_id = u.id AND l.link_type = 'semantic')", bank)
        op = await conn.fetchrow("SELECT status, retry_count FROM async_operations WHERE bank_id = $1 "
                                 "AND operation_type = 'retain' AND task_payload IS NOT NULL "
                                 "ORDER BY created_at DESC LIMIT 1", bank)
    print(json.dumps({"units": units, "semantic_links": sem, "units_without_semantic_link": units_without,
                      "operation": dict(op) if op else None}))
    await e.close()


def driver():
    import importlib.metadata
    import shutil

    scratch = Path(tempfile.mkdtemp(prefix="hs-repro-"))
    c = rig.Cluster(scratch)
    url = c.start()
    env = {"PATH": "/usr/bin:/bin", "HOME": str(Path.home()), "PYTHONHASHSEED": "0"}
    me = [sys.executable, "-I", __file__]
    try:
        a = subprocess.run(me + ["a", url, BANK], capture_output=True, text=True, env=env, timeout=300)
        b = subprocess.run(me + ["b", url, BANK], capture_output=True, text=True, env=env, timeout=300)
        ctl = subprocess.run(me + ["fresh", url, BANK + "-control"], capture_output=True, text=True, env=env,
                             timeout=300)
    finally:
        c.stop()
        shutil.rmtree(scratch, ignore_errors=True)
    killed = json.loads(b.stdout.strip().splitlines()[-1]) if b.returncode == 0 else {"error": b.stderr[-3000:]}
    control = json.loads(ctl.stdout.strip().splitlines()[-1]) if ctl.returncode == 0 else {"error": ctl.stderr[-3000:]}
    ok = (a.returncode == 17 and killed.get("units", 0) > 0 and killed.get("semantic_links") == 0
          and control.get("semantic_links", 0) > 0)
    print(json.dumps({"finding": "C1", "status": "confirmed" if ok else "not-reproducible",
                      "hindsight_api_version": importlib.metadata.version("hindsight-api-slim"),
                      "phase_a_exit_code": a.returncode, "killed_then_retried": killed, "control_no_kill": control},
                     indent=2, default=str))


if __name__ == "__main__":
    if len(sys.argv) == 1:
        driver()
    elif sys.argv[1] == "a":
        asyncio.run(phase_a(sys.argv[2], sys.argv[3]))
    else:
        asyncio.run(phase_b(sys.argv[2], sys.argv[3], sys.argv[1] == "fresh"))
