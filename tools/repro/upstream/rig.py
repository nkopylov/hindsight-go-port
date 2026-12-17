"""Shared rig of the queue repros.

Runs an installed hindsight_api (`pip install hindsight-api-slim==X` or the source tree) in this process:
a throwaway Postgres cluster with pgvector, a MemoryEngine with the mock LLM, and WorkerPollers driven step
by step. Task bodies are replaced by scripted coroutines that wait on barriers (monkeypatch); the claim SQL,
completion writes, poller terminal writes and the cancel/retry/status APIs stay the original code.

Postgres: set PG_BIN to a bin directory with initdb/postgres/pg_isready/createdb and pgvector installed,
or let it find a pg0 install under ~/.pg0/installation/*/bin. No network or LLM calls are made.
"""

import asyncio
import contextlib
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import uuid
from pathlib import Path


BASE_ENV = {
    "HINDSIGHT_API_LLM_PROVIDER": "mock",
    "HINDSIGHT_API_LLM_MODEL": "mock",
    "HINDSIGHT_API_LLM_API_KEY": "dummy",
    "HINDSIGHT_API_EMBEDDINGS_PROVIDER": "openai",
    "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL": "text-embedding-3-small",
    "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY": "dummy",
    "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL": "http://127.0.0.1:9/v1",
    "HINDSIGHT_API_RERANKER_PROVIDER": "rrf",
    "HINDSIGHT_API_ENABLE_RERANKING": "false",
    "HINDSIGHT_API_ENABLE_TEXT_SEARCH": "false",
    "HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION": "false",
    "HINDSIGHT_API_WORKER_MAX_RETRIES": "3",
    "HINDSIGHT_API_WORKER_TASK_RETRY_BACKOFF_SECONDS": "3600",
    "HINDSIGHT_API_WORKER_MAX_SLOTS": "2",
    "HINDSIGHT_API_WORKER_CONSOLIDATION_RESERVED_SLOTS": "0",
    "HINDSIGHT_API_CONSOLIDATION_RECONCILE_INTERVAL_SECONDS": "1000000000",
    "HINDSIGHT_API_RETENTION_SWEEP_INTERVAL_SECONDS": "1000000000",
    "HINDSIGHT_API_OPERATION_CLEANUP_INTERVAL_SECONDS": "1000000000",
    "HINDSIGHT_API_ATTACHMENT_SWEEP_INTERVAL_SECONDS": "1000000000",
    "HINDSIGHT_API_MENTAL_MODEL_REFRESH_TICK_SECONDS": "1000000000",
    "HINDSIGHT_API_MAINTENANCE_START_JITTER_SECONDS": "0",
    "HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS": "1000000000",
    "HINDSIGHT_API_SKIP_LLM_VERIFICATION": "true",
    "PYTHONHASHSEED": "0",
    "TZ": "UTC",
}

BANK = "repro"


def pg_bin() -> Path:
    if os.environ.get("PG_BIN"):
        return Path(os.environ["PG_BIN"])
    for d in sorted((Path.home() / ".pg0" / "installation").glob("*/bin"), reverse=True):
        if (d / "postgres").exists():
            return d
    raise RuntimeError("postgres with pgvector not found: set PG_BIN")


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Cluster:
    """A throwaway Postgres cluster in a temp dir; removed on stop."""

    def __init__(self, scratch: Path):
        self.dir = Path(tempfile.mkdtemp(prefix="pg-", dir=scratch))
        self.port = free_port()
        self.proc = None

    def start(self):
        b = pg_bin()
        env = {"PATH": "/usr/bin:/bin", "TZ": "UTC", "LC_ALL": "en_US.UTF-8"}
        data = self.dir / "data"
        subprocess.run([str(b / "initdb"), "-D", str(data), "-U", "hindsight", "--auth=trust", "--encoding=UTF8",
                        "--locale=en_US.UTF-8", "--no-sync"], env=env, check=True, capture_output=True)
        with open(data / "postgresql.conf", "a") as f:
            f.write("\ntimezone = 'UTC'\nfsync = off\nsynchronous_commit = off\nfull_page_writes = off\n")
        self.log = open(self.dir / "postgres.log", "w")
        self.proc = subprocess.Popen([str(b / "postgres"), "-D", str(data), "-c", f"port={self.port}",
                                      "-c", "listen_addresses=127.0.0.1", "-c", "unix_socket_directories="],
                                     env=env, stdout=self.log, stderr=subprocess.STDOUT)
        deadline = time.monotonic() + 60
        while subprocess.run([str(b / "pg_isready"), "-h", "127.0.0.1", "-p", str(self.port)],
                             capture_output=True).returncode != 0:
            if time.monotonic() > deadline or self.proc.poll() is not None:
                raise RuntimeError(f"postgres did not start, see {self.dir}/postgres.log")
            time.sleep(0.1)
        subprocess.run([str(b / "createdb"), "-h", "127.0.0.1", "-p", str(self.port), "-U", "hindsight", "hindsight"],
                       env=env, check=True, capture_output=True)
        return f"postgresql://hindsight@127.0.0.1:{self.port}/hindsight"

    def stop(self):
        if self.proc is not None and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(30)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()
        if getattr(self, "log", None):
            self.log.close()
        shutil.rmtree(self.dir, ignore_errors=True)


class Body:
    """One scripted task execution: started, then held until the repro releases it with an outcome."""

    def __init__(self, op_id: str, n: int):
        self.op_id = op_id
        self.n = n
        self.started = asyncio.Event()
        self.ended = asyncio.Event()
        self._go = asyncio.Event()
        self._outcome = None

    def release(self, outcome="ok"):
        self._outcome = outcome
        self._go.set()

    async def run(self):
        self.started.set()
        try:
            await self._go.wait()
            o = self._outcome
            if o == "ok":
                return None
            if isinstance(o, BaseException):
                raise o
            if callable(o):
                return await o()
            raise RuntimeError(f"unknown outcome {o!r}")
        finally:
            self.ended.set()


class Rig:
    """Engine + pollers on a fresh cluster. Bodies of retain, consolidation and refresh tasks are scripted."""

    def __init__(self, scratch: Path, env: dict | None = None):
        self.scratch = scratch
        self.extra_env = env or {}
        self.cluster = None
        self.engine = None
        self.pollers = {}
        self.bodies: list[Body] = []
        self.trace: list[str] = []
        self._body_waiters: list[asyncio.Future] = []

    async def __aenter__(self):
        self.cluster = Cluster(self.scratch)
        url = self.cluster.start()
        os.environ.update(BASE_ENV)
        os.environ.update(self.extra_env)
        os.environ["HINDSIGHT_API_DATABASE_URL"] = url
        from hindsight_api.config import clear_config_cache
        from hindsight_api.engine.memory_engine import MemoryEngine

        clear_config_cache()

        self.engine = MemoryEngine(run_migrations=True)
        await self.engine.initialize()
        self._patch_bodies()
        return self

    async def __aexit__(self, *exc):
        for p in self.pollers.values():
            for info in list(p._active_tasks.values()):
                if not info.bg_task.done():
                    info.bg_task.cancel()
        await asyncio.sleep(0)
        for b in self.bodies:
            if not b._go.is_set():
                b.release(RuntimeError("repro teardown"))
        with contextlib.suppress(Exception):
            await asyncio.wait_for(self.engine.close(), 30)
        self.cluster.stop()

    def _patch_bodies(self):
        rig = self

        async def scripted(task_dict):
            b = Body(task_dict.get("operation_id"), len(rig.bodies))
            rig.bodies.append(b)
            rig.log(f"body #{b.n} of {short(b.op_id)} ({task_dict.get('type')}) started")
            waiters, rig._body_waiters = rig._body_waiters, []
            for w in waiters:
                if not w.done():
                    w.set_result(b)
            r = await b.run()
            rig.log(f"body #{b.n} of {short(b.op_id)} ended")
            return r

        e = self.engine

        async def batch_retain(task_dict):
            return await scripted(task_dict)

        async def consolidation(task_dict):
            await scripted(task_dict)
            return {"processed": 0, "created": 0, "updated": 0, "deleted": 0, "skipped": 0}

        async def refresh(task_dict):
            await scripted(task_dict)
            return None

        e._handle_batch_retain = batch_retain
        e._handle_consolidation = consolidation
        e._handle_refresh_mental_model = refresh
        e._mental_model_refreshed_event = lambda *a, **k: None

        if e._webhook_client is not None:
            from types import SimpleNamespace

            async def webhook_request(method, url, headers=None, **k):
                r = await scripted({"operation_id": (headers or {}).get("X-Hindsight-Delivery-Id"),
                                    "type": "webhook_delivery (HTTP call)"})
                return r if r is not None else SimpleNamespace(status_code=200, body="ok")

            e._webhook_client.request = webhook_request

    async def submit(self, operation_type, task_type=None, bank_id=BANK, payload=None, **kw):
        r = await self.engine._submit_async_operation(
            bank_id=bank_id, operation_type=operation_type, task_type=task_type or operation_type,
            task_payload=payload or {}, **kw)
        return str(r["operation_id"])

    async def submit_webhook(self, bank_id=BANK):
        op = await self.submit("webhook_delivery", bank_id=bank_id, payload={
            "url": "http://127.0.0.1:9/hook", "event_type": "consolidation.completed", "payload": {"repro": True}})
        self.log(f"submit webhook_delivery {short(op)}")
        return op

    def log(self, msg: str):
        self.trace.append(msg)

    def poller(self, worker_id: str, **kw):
        from hindsight_api.worker.poller import WorkerPoller

        p = self.pollers.get(worker_id)
        if p is None:
            e = self.engine
            p = WorkerPoller(
                backend=e._require_backend(),
                worker_id=worker_id,
                executor=e.execute_task,
                poll_interval_ms=50,
                tenant_extension=e._tenant_extension,
                max_slots=kw.get("max_slots", 2),
                slot_reservations=kw.get("slot_reservations", {}),
                max_retries=kw.get("max_retries", 3),
            )
            self.pollers[worker_id] = p
        return p

    async def sql(self, q, *args):
        from hindsight_api.engine.db_utils import acquire_with_retry

        async with acquire_with_retry(self.engine._require_backend()) as conn:
            return await conn.fetch(q, *args)

    async def bank(self, bank_id=BANK):
        from hindsight_api.models import RequestContext

        await self.engine.ensure_bank_profile(bank_id, request_context=RequestContext(internal=True))
        return bank_id

    async def submit_append(self, document_id="doc-1", text="turn", bank_id=BANK):
        return await self.submit_retain_items(
            [{"content": text, "document_id": document_id, "update_mode": "append"}], bank_id)

    async def submit_retain_items(self, items, bank_id=BANK):
        """Answers the batch's only child (the claimable retain row), or None when it was split."""
        from hindsight_api.models import RequestContext

        r = await self.engine.submit_async_retain(bank_id, items, request_context=RequestContext(internal=True))
        rows = await self.sql(
            "SELECT operation_id FROM async_operations WHERE result_metadata::jsonb @> $1::jsonb "
            "ORDER BY created_at, operation_id",
            json.dumps({"parent_operation_id": r["operation_id"]}),
        )
        child = str(rows[0]["operation_id"]) if len(rows) == 1 else None
        self.log(f"submit retain {short(r['operation_id'])} -> child {short(child)}")
        return child

    async def submit_consolidation(self, scopes=(("shared",),), bank_id=BANK):
        from hindsight_api.models import RequestContext

        r = await self.engine.submit_async_consolidation(
            bank_id, request_context=RequestContext(internal=True),
            observation_scopes=[list(s) for s in scopes] if scopes is not None else None,
        )
        self.log(f"submit consolidation {short(r['operation_id'])}" + (" (deduplicated)" if r.get("deduplicated") else ""))
        return str(r["operation_id"])

    async def cancel(self, op_id, bank_id=BANK):
        from hindsight_api.models import RequestContext

        await self.engine.cancel_operation(bank_id, op_id, request_context=RequestContext(internal=True))
        self.log(f"cancel {short(op_id)} -> {await self.status(op_id)}")

    async def retry_op(self, op_id, bank_id=BANK):
        from hindsight_api.models import RequestContext

        await self.engine.retry_operation(bank_id, op_id, request_context=RequestContext(internal=True))
        self.log(f"retry_operation {short(op_id)} -> {await self.status(op_id)}")

    async def get_status(self, op_id, bank_id=BANK):
        from hindsight_api.models import RequestContext

        r = await self.engine.get_operation_status(bank_id, op_id, request_context=RequestContext(internal=True))
        self.log(f"GET status {short(op_id)} -> {r['status']}")
        return r

    async def row(self, op_id):
        rows = await self.sql(
            "SELECT status, worker_id, retry_count, next_retry_at, error_message FROM async_operations "
            "WHERE operation_id = $1", uuid.UUID(op_id))
        return dict(rows[0]) if rows else None

    async def status(self, op_id):
        rows = await self.sql("SELECT status FROM async_operations WHERE operation_id = $1", uuid.UUID(op_id))
        return rows[0]["status"] if rows else None

    async def claim(self, worker_id, **kw):
        p = self.poller(worker_id, **kw)
        tasks = await p.claim_batch()
        self.log(f"{worker_id} claims " + (", ".join(
            short(t.operation_id) + (f" (+{','.join(short(x) for x in t.folded_operation_ids)})"
                                     if t.folded_operation_ids else "") for t in tasks) or "nothing"))
        return tasks

    async def start(self, worker_id, task):
        """Hands a claimed task to its poller's executor (PO execute_task) and waits until its body starts."""
        p = self.pollers[worker_id]
        waiter = asyncio.get_running_loop().create_future()
        self._body_waiters.append(waiter)
        await p.execute_task(task)
        bg = p._active_tasks[task.operation_id].bg_task
        done, _ = await asyncio.wait([waiter, bg], timeout=30, return_when=asyncio.FIRST_COMPLETED)
        if waiter in done:
            return waiter.result()
        waiter.cancel()
        if bg in done:
            self.log(f"{worker_id} executor of {short(task.operation_id)} ended without running the body")
            return None
        raise TimeoutError("body did not start")

    async def finish(self, worker_id, task, body: Body, outcome="ok"):
        """Releases a body and waits until its executor (engine completion + poller terminal write) ends."""
        p = self.pollers[worker_id]
        info = p._active_tasks.get(task.operation_id)
        body.release(outcome)
        if info is not None:
            await asyncio.wait_for(asyncio.shield(info.bg_task), 60)
        await asyncio.sleep(0)

    async def tick(self, op_id):
        """The model's Tick: next_retry_at of the row passes (the clock moves; the row is otherwise untouched)."""
        await self.sql("UPDATE async_operations SET next_retry_at = now() - interval '1 second' WHERE operation_id = $1",
                       uuid.UUID(op_id))
        self.log(f"tick: next_retry_at of {short(op_id)} passes")


def short(op_id):
    return str(op_id)[:8] if op_id else op_id


def transient(msg="provider down (repro)"):
    return RuntimeError(msg)


def result(finding, configs, confirmed, rig, observed, why):
    return {
        "finding": finding,
        "configs": configs,
        "status": "confirmed" if confirmed else "not-reproducible",
        "why": why,
        "observed": observed,
        "steps": list(rig.trace) if rig is not None else [],
    }


def scratch_dir() -> Path:
    return Path(tempfile.mkdtemp(prefix="hs-repro-"))


def run(main):
    """Entry point of one repro module: prints its result JSON."""
    import importlib.metadata

    d = scratch_dir()
    try:
        res = asyncio.run(main(d))
    finally:
        shutil.rmtree(d, ignore_errors=True)
    res["hindsight_api_version"] = importlib.metadata.version("hindsight-api-slim")
    json.dump(res, sys.stdout, indent=2, default=str)
    sys.stdout.write("\n")
    return 0
