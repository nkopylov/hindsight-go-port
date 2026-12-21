"""Golden SQL of phase 4 (plan phase 4, P4.0; gate G4.1).

Run: python -I tools/goldens/render_sql_phase4.py            # write testdata/sql/phase4/*.sql
     python -I tools/goldens/render_sql_phase4.py --check    # re-render, compare byte for byte

Each manifest entry calls the real 1.3.0 function (refpatched venv .venv-ref) on a fake asyncpg
connection that records every statement and answers from the entry's canned rows. One file per
entry holds the statements in execution order:

    -- golden: <name>
    -- source: <module>:<function>
    -- statement <n> <method> <args as JSON>
    <the SQL text exactly as Python sent it>

The SQL text runs from the line after its header to the line before the next header (or EOF),
without the final newline. Args are encoded as {"datetime": isoformat()}, {"float": repr},
{"bytes": hex}, uuid strings or plain JSON. Clocks and uuid4 are frozen so a re-render is
byte-identical.
"""

import argparse
import asyncio
import contextlib
import datetime as dt
import json
import logging
import os
import pathlib
import sys
import uuid

ROOT = pathlib.Path(__file__).resolve().parents[2]
OUT = ROOT / "testdata" / "sql" / "phase4"
VENV_PY = ROOT / ".venv-ref" / "bin" / "python"

try:
    import hindsight_api  # noqa: F401
except ImportError:
    if VENV_PY.exists() and pathlib.Path(sys.executable).resolve() != VENV_PY.resolve():
        os.execv(str(VENV_PY), [str(VENV_PY), "-I", __file__, *sys.argv[1:]])
    sys.exit("render_sql_phase4: hindsight_api is not importable; create .venv-ref first")

FROZEN = dt.datetime(2026, 3, 14, 12, 0, 0, tzinfo=dt.UTC)
T1 = dt.datetime(2026, 3, 1, 9, 30, 0, tzinfo=dt.UTC)
T2 = dt.datetime(2026, 3, 2, 10, 45, 0, tzinfo=dt.UTC)
BANK = "bank-a"
OP = uuid.UUID("00000000-0000-4000-8000-000000000001")
OP2 = uuid.UUID("00000000-0000-4000-8000-000000000002")
PARENT = uuid.UUID("00000000-0000-4000-8000-0000000000aa")
OBS = uuid.UUID("00000000-0000-4000-8000-0000000000b1")
TWIN = uuid.UUID("00000000-0000-4000-8000-0000000000b2")
F1 = uuid.UUID("00000000-0000-4000-8000-0000000000f1")
F2 = uuid.UUID("00000000-0000-4000-8000-0000000000f2")
F3 = uuid.UUID("00000000-0000-4000-8000-0000000000f3")
OPS_TABLE = "async_operations"


class _Frozen(dt.datetime):
    @classmethod
    def now(cls, tz=None):
        return FROZEN if tz is not None else FROZEN.replace(tzinfo=None)

    @classmethod
    def utcnow(cls):
        return FROZEN.replace(tzinfo=None)


def _encode(v):
    if v is None or isinstance(v, (bool, int, str)):
        return v
    if isinstance(v, float):
        return {"float": repr(v)}
    if isinstance(v, dt.datetime):
        return {"datetime": v.isoformat()}
    if isinstance(v, uuid.UUID):
        return str(v)
    if isinstance(v, (bytes, bytearray)):
        return {"bytes": bytes(v).hex()}
    if isinstance(v, (list, tuple)):
        return [_encode(x) for x in v]
    if isinstance(v, dict):
        return {k: _encode(x) for k, x in v.items()}
    raise TypeError(f"cannot encode {type(v).__name__}")


class Row(dict):
    def __getitem__(self, k):
        if isinstance(k, int):
            return list(self.values())[k]
        return super().__getitem__(k)


class _Conn:
    """Records statements; answers[i] = (needle, value) pairs consumed first match first."""

    backend_type = "postgresql"

    def __init__(self, answers):
        self.calls = []
        self._answers = list(answers)

    def _answer(self, sql, default):
        for i, (needle, value) in enumerate(self._answers):
            if needle in sql:
                del self._answers[i]
                if isinstance(value, BaseException):
                    raise value
                return value
        return default

    def _rec(self, method, sql, args):
        self.calls.append((method, sql, _encode(list(args))))

    async def execute(self, sql, *args):
        self._rec("execute", sql, args)
        return self._answer(sql, "UPDATE 1")

    async def execute_rows_affected(self, sql, *args):
        self._rec("execute", sql, args)
        return self._answer(sql, 1)

    async def executemany(self, sql, argsets):
        self._rec("executemany", sql, [list(a) for a in argsets])

    async def fetch(self, sql, *args):
        self._rec("fetch", sql, args)
        return self._answer(sql, [])

    async def fetchrow(self, sql, *args):
        self._rec("fetchrow", sql, args)
        rows = self._answer(sql, [])
        return rows[0] if rows else None

    async def fetchval(self, sql, *args):
        self._rec("fetchval", sql, args)
        return self._answer(sql, None)

    @contextlib.asynccontextmanager
    async def transaction(self):
        yield self


class _Backend:
    _wraps_backend = True
    backend_type = "postgresql"

    def __init__(self, conn):
        from hindsight_api.engine.db.ops_postgresql import PostgreSQLOps

        self._conn = conn
        self.ops = PostgreSQLOps()

    @contextlib.asynccontextmanager
    async def acquire(self):
        yield self._conn


def _rows(*dicts):
    return [Row(d) for d in dicts]


def _poller(backend, **kw):
    from hindsight_api.worker.poller import WorkerPoller

    async def _executor(_task):
        return None

    return WorkerPoller(backend, "worker-1", _executor, **kw)


def _engine(backend):
    from hindsight_api.engine.memory_engine import MemoryEngine
    from hindsight_api.webhooks.manager import WebhookManager

    eng = MemoryEngine.__new__(MemoryEngine)
    eng._backend = backend

    async def _get_backend():
        return backend

    eng._get_backend = _get_backend
    eng._webhook_manager = WebhookManager(backend, [])
    return eng


def _store():
    from hindsight_api.engine.memories import get_memories

    return get_memories()


def _fq(t):
    from hindsight_api.engine.schema import fq_table

    return fq_table(t)


def _bounds():
    from hindsight_api.engine.consolidation.consolidator import _TemporalBounds

    return _TemporalBounds(event_date=T1, occurred_start=T1, occurred_end=T2, mentioned_at=T2)


def _parent_answers(statuses):
    return [
        ("SELECT result_metadata, bank_id", _rows({"result_metadata": {"parent_operation_id": str(PARENT)}, "bank_id": BANK})),
        ("FOR UPDATE", _rows({"operation_id": PARENT})),
        ("result_metadata::jsonb @>", _rows(*({"status": s, "error_message": "boom" if s == "failed" else None} for s in statuses))),
    ]


def _claimed(op_id, rid=0):
    return _rows({"operation_id": op_id, "operation_type": "retain", "task_payload": "{}", "retry_count": rid,
                  "serialization_key": None, "bank_id": BANK, "created_at": T1, "tier": 0})


# ---- manifest -----------------------------------------------------------------------------------
# name -> (source, answers, coroutine(conn, backend))

M = {}


def case(name, source, answers=()):
    def deco(fn):
        assert name not in M, name
        M[name] = (source, answers, fn)
        return fn

    return deco


OPS = "engine/db/ops_postgresql.py:PostgreSQLOps"
POLL = "worker/poller.py:WorkerPoller"
MAINT = "engine/maintenance.py:MaintenanceLoop"
ME = "engine/memory_engine.py:MemoryEngine"
CONS = "engine/consolidation/consolidator.py"
STORE = "engine/memories/pg"


@case("claim_reserved", f"{OPS}._claim_reserved_tasks")
async def _(c, b):
    await b.ops._claim_reserved_tasks(c, OPS_TABLE, 2, "retain")


@case("claim_shared", f"{OPS}._claim_shared_tasks")
async def _(c, b):
    await b.ops._claim_shared_tasks(c, OPS_TABLE, [], 3, "")


@case("claim_shared_excluding", f"{OPS}._claim_shared_tasks")
async def _(c, b):
    await b.ops._claim_shared_tasks(c, OPS_TABLE, [OP], 3, BANK)


@case("claim_consolidation_plain", f"{OPS}._claim_consolidation_plain")
async def _(c, b):
    await b.ops._claim_consolidation_plain(c, OPS_TABLE, [], 2)


@case("claim_consolidation_plain_excluding", f"{OPS}._claim_consolidation_plain")
async def _(c, b):
    await b.ops._claim_consolidation_plain(c, OPS_TABLE, [OP], 2)


@case("claim_consolidation_like", f"{OPS}._claim_consolidation_like")
async def _(c, b):
    await b.ops._claim_consolidation_like(c, OPS_TABLE, [], 2, ["prod-%", "vip-%"])


@case("claim_consolidation_like_excluding", f"{OPS}._claim_consolidation_like")
async def _(c, b):
    await b.ops._claim_consolidation_like(c, OPS_TABLE, [OP], 2, ["prod-%"])


@case("claim_consolidation_not_like", f"{OPS}._claim_consolidation_not_like")
async def _(c, b):
    await b.ops._claim_consolidation_not_like(c, OPS_TABLE, [], 2, ["prod-%", "shadow-%"])


@case("claim_consolidation_not_like_excluding", f"{OPS}._claim_consolidation_not_like")
async def _(c, b):
    await b.ops._claim_consolidation_not_like(c, OPS_TABLE, [OP], 2, ["prod-%"])


@case("claim_consolidation_not_like_bare", f"{OPS}._claim_consolidation_not_like")
async def _(c, b):
    await b.ops._claim_consolidation_not_like(c, OPS_TABLE, [], 2, [])


@case("claim_tasks_pools", f"{OPS}.claim_tasks", [("o.operation_type = $1", _claimed(OP)), ("WITH rot AS", _claimed(OP2))])
async def _(c, b):
    await b.ops.claim_tasks(c, OPS_TABLE, "worker-1", {"consolidation": 2, "retain": 1}, 3, bank_cursor="")


@case("claim_tasks_priority", f"{OPS}.claim_tasks", [("LIKE ANY", _claimed(OP))])
async def _(c, b):
    await b.ops.claim_tasks(
        c, OPS_TABLE, "worker-1", {"consolidation": 2}, 0,
        consolidation_bank_priority={"shadow-*": 1, "prod-*": 10, "*": 5, "vip-*": 10},
    )


@case("claim_tasks_priority_catch_all_only", f"{OPS}.claim_tasks")
async def _(c, b):
    await b.ops.claim_tasks(c, OPS_TABLE, "worker-1", {"consolidation": 1}, 0, consolidation_bank_priority={"*": 3})


@case("mark_operations_processing", f"{OPS}.mark_operations_processing")
async def _(c, b):
    await b.ops.mark_operations_processing(c, OPS_TABLE, "worker-1", [OP, OP2])


@case("fetch_foldable_retain_peers", f"{OPS}.fetch_foldable_retain_peers")
async def _(c, b):
    await b.ops.fetch_foldable_retain_peers(c, OPS_TABLE, BANK, "doc:d1", 7)


@case("prune_terminal_operations", f"{OPS}.prune_terminal_operations",
      [("candidate_operation.operation_id\n", _rows({"operation_id": OP}, {"operation_id": OP2}))])
async def _(c, b):
    await b.ops.prune_terminal_operations(c, '"public".async_operations', T1, batch_size=500)


@case("scan_active_schemas_routine", f"{POLL}._scan_active_schemas", [("pg_proc", True)])
async def _(c, b):
    await _poller(b)._scan_active_schemas(c, [None, "tenant_a"])


@case("scan_active_schemas_by_exists", f"{POLL}._scan_active_schemas", [("pg_proc", False)])
async def _(c, b):
    await _poller(b)._scan_active_schemas(c, [None, "tenant_a"])


@case("mark_completed_parent_completed", f"{POLL}._mark_completed", _parent_answers(["completed", "completed"]))
async def _(c, b):
    await _poller(b)._mark_completed(str(OP), None)


@case("mark_failed_parent_failed", f"{POLL}._mark_failed", _parent_answers(["failed", "completed"]))
async def _(c, b):
    await _poller(b)._mark_failed(str(OP), "RuntimeError: boom", None)


@case("mark_completed_parent_cancelled", f"{POLL}._mark_completed", _parent_answers(["completed", "cancelled"]))
async def _(c, b):
    await _poller(b)._mark_completed(str(OP), None)


@case("schedule_retry", f"{POLL}._schedule_retry")
async def _(c, b):
    await _poller(b)._schedule_retry(str(OP), T2, "RuntimeError: boom", None)


@case("defer_count", f"{POLL}._defer_count", [("result_metadata->>", "2")])
async def _(c, b):
    from hindsight_api.worker.poller import ClaimedTask

    await _poller(b)._defer_count(ClaimedTask(operation_id=str(OP), task_dict={}, schema=None))


@case("defer_operation", f"{POLL}._defer_operation")
async def _(c, b):
    await _poller(b)._defer_operation(str(OP), T2, "rate limited", None, {"rate_limit_defer_count": 1})


@case("operations_table_dropped", f"{POLL}._operations_table_dropped")
async def _(c, b):
    import asyncpg

    from hindsight_api.worker.poller import ClaimedTask

    err = asyncpg.exceptions.UndefinedTableError('relation "tenant_a.async_operations" does not exist')
    await _poller(b)._operations_table_dropped(ClaimedTask(operation_id=str(OP), task_dict={}, schema="tenant_a"), err)


@case("reclaim_own_processing_tasks", f"{POLL}._reclaim_own_processing_tasks",
      [("RETURNING operation_id", _rows({"operation_id": OP})), *_parent_answers(["failed"])])
async def _(c, b):
    await _poller(b, max_retries=3)._reclaim_own_processing_tasks(None)


@case("reclaim_own_processing_tasks_claimed_before", f"{POLL}._reclaim_own_processing_tasks")
async def _(c, b):
    await _poller(b, max_retries=3)._reclaim_own_processing_tasks(None, claimed_before=T1)


@case("release_own_tasks", f"{POLL}.release_own_tasks")
async def _(c, b):
    p = _poller(b, max_retries=3)
    p._claimed_schemas = {None}
    await p.release_own_tasks()


@case("recover_own_tasks", f"{POLL}.recover_own_tasks")
async def _(c, b):
    await _poller(b, max_retries=3).recover_own_tasks(claimed_before=T1)


@case("recover_batch_operations", f"{POLL}._recover_batch_operations",
      [("result_metadata ? 'batch_id'", _rows({"operation_id": OP, "task_payload": "{}", "result_metadata": '{"batch_id": "b1"}'}))])
async def _(c, b):
    await _poller(b)._recover_batch_operations(None, claimed_before=T1)


@case("reconcile_orphaned_parents_completed", f"{POLL}._reconcile_orphaned_parents",
      [("parent.operation_type = 'batch_retain'", _rows({"operation_id": PARENT, "bank_id": BANK})),
       ("FOR UPDATE", _rows({"status": "pending"})),
       ("result_metadata::jsonb @>", _rows({"status": "completed", "error_message": None}))])
async def _(c, b):
    await _poller(b)._reconcile_orphaned_parents(None)


@case("reconcile_orphaned_parents_failed", f"{POLL}._reconcile_orphaned_parents",
      [("parent.operation_type = 'batch_retain'", _rows({"operation_id": PARENT, "bank_id": BANK})),
       ("FOR UPDATE", _rows({"status": "pending"})),
       ("result_metadata::jsonb @>", _rows({"status": "failed", "error_message": "boom"}))])
async def _(c, b):
    await _poller(b)._reconcile_orphaned_parents(None)


@case("reconcile_orphaned_parents_childless", f"{POLL}._reconcile_orphaned_parents",
      [("parent.operation_type = 'batch_retain'", _rows({"operation_id": PARENT, "bank_id": BANK})),
       ("FOR UPDATE", _rows({"status": "pending"}))])
async def _(c, b):
    await _poller(b)._reconcile_orphaned_parents(None)


@case("progress_stats_log", f"{POLL}._log_progress_if_due", [("pg_proc", False), ("EXISTS(SELECT 1", True)])
async def _(c, b):
    await _poller(b)._log_progress_if_due()


@case("check_op_alive", f"{ME}._check_op_alive")
async def _(c, b):
    await _engine(b)._check_op_alive(str(OP))


@case("delete_operation_record", f"{ME}._delete_operation_record")
async def _(c, b):
    await _engine(b)._delete_operation_record(str(OP))


@case("write_operation_progress", f"{ME}._write_operation_progress")
async def _(c, b):
    await _engine(b)._write_operation_progress(str(OP), stage="consolidating", processed=8, total=20,
                                               detail={"batches": 1})


@case("mark_operation_failed", f"{ME}._mark_operation_failed", [("RETURNING operation_id", _rows({"operation_id": OP}))])
async def _(c, b):
    await _engine(b)._mark_operation_failed(str(OP), "RuntimeError: boom", "(traceback unavailable)")


@case("mark_operation_completed_and_fire_webhook", f"{ME}._mark_operation_completed_and_fire_webhook",
      [("RETURNING operation_id", _rows({"operation_id": OP})),
       ("FROM \"public\".webhooks", _rows({"id": OP2, "bank_id": BANK, "url": "http://127.0.0.1:9/hook", "secret": "s3",
                                           "event_types": ["consolidation.completed"], "enabled": True,
                                           "http_config": None}))])
async def _(c, b):
    await _engine(b)._mark_operation_completed_and_fire_webhook(
        str(OP), BANK, "completed", {"observations_created": 1, "observations_updated": 2, "observations_deleted": 0},
        schema="public",
    )


@case("find_other_pending_consolidation", f"{ME}._find_other_pending_consolidation",
      [("operation_type = 'consolidation'", OP2)])
async def _(c, b):
    await _engine(b)._find_other_pending_consolidation(bank_id=BANK, operation_id=str(OP))


@case("mark_operation_superseded", f"{ME}._mark_operation_superseded")
async def _(c, b):
    await _engine(b)._mark_operation_superseded(str(OP), str(OP2), "RuntimeError: boom")


@case("record_mental_model_refresh_failure", f"{ME}._record_mental_model_refresh_failure")
async def _(c, b):
    await _engine(b)._record_mental_model_refresh_failure(
        BANK, "mm-1", outcome="refresh_failed_error", failure_reason="unexpected_error",
        error_message="_WallTimeoutExceeded: refresh ran past 600s",
    )


@case("update_webhook_delivery_metadata", f"{ME}._update_webhook_delivery_metadata")
async def _(c, b):
    await _engine(b)._update_webhook_delivery_metadata(str(OP), 500, "upstream error")


@case("fire_event_with_conn", "webhooks/manager.py:WebhookManager.fire_event_with_conn",
      [("webhooks", _rows({"id": OP2, "bank_id": None, "url": "http://127.0.0.1:9/hook", "secret": None,
                           "event_types": ["retain.completed"], "enabled": True, "http_config": '{"method": "POST"}'}))])
async def _(c, b):
    from hindsight_api.webhooks.manager import WebhookManager
    from hindsight_api.webhooks.models import RetainEventData, WebhookEvent, WebhookEventType

    ev = WebhookEvent(event=WebhookEventType.RETAIN_COMPLETED, bank_id=BANK, operation_id=str(OP), status="completed",
                      timestamp=FROZEN, data=RetainEventData(document_id="d1", tags=["shared"], memory_unit_count=2))
    await WebhookManager(b, []).fire_event_with_conn(ev, c, schema=None)


@case("insert_webhook_delivery_task", f"{OPS}.insert_webhook_delivery_task")
async def _(c, b):
    await b.ops.insert_webhook_delivery_task(c, OPS_TABLE, OP, BANK, '{"type": "webhook_delivery"}', FROZEN)


@case("get_webhooks_for_dispatch", f"{OPS}.get_webhooks_for_dispatch")
async def _(c, b):
    await b.ops.get_webhooks_for_dispatch(c, "webhooks", BANK)


def _maint(b):
    import types

    from hindsight_api.engine.maintenance import MaintenanceLoop

    class _Tenants:
        async def list_tenants(self):
            from hindsight_api.extensions.tenant import Tenant

            return [Tenant(schema="public")]

    eng = types.SimpleNamespace(_backend=b, _tenant_extension=_Tenants())

    async def _purge_exports(conn, table, cutoff, *, batch_size):
        from hindsight_api.engine.memory_engine import MemoryEngine

        return await MemoryEngine.purge_expired_export_archives(None, conn, table, cutoff, batch_size=batch_size)

    eng.purge_expired_export_archives = _purge_exports

    async def _stale(conn, bank_id, row):
        return False

    eng.compute_mental_model_is_stale = _stale
    return MaintenanceLoop(eng)


@case("retention_audit_log", f"{MAINT}._purge_expired", [("schemas_with_expired_rows", _rows({"s": "public"})), ("WITH expired", 3)])
async def _(c, b):
    await _maint(b)._purge_expired("audit_log", "started_at", 30)


@case("retention_llm_requests", f"{MAINT}._purge_expired", [("schemas_with_expired_rows", _rows({"s": "public"})), ("WITH expired", 0)])
async def _(c, b):
    await _maint(b)._purge_expired("llm_requests", "started_at", 1)


# Session retention is per bank (1.4.0): one read of the banks with their own window, then one purge per window.
_OWN = [("schemas_with_expired_rows", _rows({"s": "public"})), ("WITH expired", 0),
        ("ILIKE '%session_retention_days%'", _rows({"bank_id": BANK, "config": {"session_retention_days": 3}}))]


@case("retention_session_moments", f"{MAINT}._purge_expired_sessions", _OWN)
async def _(c, b):
    await _maint(b)._purge_expired_sessions("session_moments", "at", 7)


@case("retention_session_turns", f"{MAINT}._purge_expired_sessions", _OWN)
async def _(c, b):
    await _maint(b)._purge_expired_sessions("session_turns", "created_at", 7)


@case("retention_session_turns_server_window", f"{MAINT}._purge_expired_sessions", _OWN[:2])
async def _(c, b):
    await _maint(b)._purge_expired_sessions("session_turns", "created_at", 7)


@case("operation_cleanup", f"{MAINT}._run_operation_cleanup", [("schemas_with_expired_operations", _rows({"s": "public"}))])
async def _(c, b):
    import types

    await _maint(b)._run_operation_cleanup(types.SimpleNamespace(operation_retention_days=30, operation_cleanup_batch_size=500))


@case("consolidation_reconcile_discovery", f"{MAINT}._run_reconcile")
async def _(c, b):
    await _maint(b)._run_reconcile()


@case("scheduled_mm_refresh_discovery", f"{MAINT}._run_scheduled_mm_refresh",
      [("mental_models_with_cron", _rows({"schema_name": "public", "bank_id": BANK, "mental_model_id": "mm-1",
                                          "refresh_cron": "0 * * * *", "last_refreshed_at": T1}))])
async def _(c, b):
    await _maint(b)._run_scheduled_mm_refresh()


@case("fetch_unconsolidated_unscoped", f"{CONS}:_fetch_unconsolidated_rows")
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _fetch_unconsolidated_rows

    await _fetch_unconsolidated_rows(c, BANK, ["world", "experience"], 8, None, 1)


@case("fetch_unconsolidated_scoped", f"{CONS}:_fetch_unconsolidated_rows")
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _fetch_unconsolidated_rows

    await _fetch_unconsolidated_rows(c, BANK, ["world", "experience"], 8, [["shared"], ["builtin-memory:user", "seed:a"]], 4)


@case("count_unconsolidated_unscoped", f"{CONS}:_count_unconsolidated_rows", [("COUNT(*)", _rows({"c": 3}))])
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _count_unconsolidated_rows

    await _count_unconsolidated_rows(c, BANK, ["world", "experience"], None)


@case("count_unconsolidated_scoped", f"{CONS}:_count_unconsolidated_rows", [("COUNT(*)", _rows({"c": 3}))])
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _count_unconsolidated_rows

    await _count_unconsolidated_rows(c, BANK, ["world", "experience"], [["shared"], ["seed:a"]])


@case("lock_consolidation_write_set", f"{STORE}/consolidation.py:lock_consolidation_write_set",
      [("source_memory_ids", _rows())])
async def _(c, b):
    await _store().lock_consolidation_write_set(conn=c, fq_table=_fq, bank_id=BANK, fact_ids=[str(F2), str(F1)],
                                                observation_ids=[str(OBS)])


@case("sources_changed_since_read", f"{CONS}:_sources_changed_since_read",
      [("updated_at FROM", _rows({"id": F1, "updated_at": T2}))])
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _sources_changed_since_read

    await _sources_changed_since_read(c, BANK, [{"id": F1, "updated_at": T1}, {"id": F2, "updated_at": T1}])


@case("lock_live_memory_ids", f"{CONS}:_filter_live_source_memories", [("FOR SHARE", _rows({"id": F1}))])
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _filter_live_source_memories

    await _filter_live_source_memories(c, BANK, [F1, F2])


@case("lock_observation_tags", f"{STORE}/consolidation.py:lock_observation_tags", [("FOR NO KEY UPDATE", _rows({"tags": ["shared"]}))])
async def _(c, b):
    await _store().lock_observation_tags(conn=c, fq_table=_fq, bank_id=BANK, observation_id=str(OBS))


@case("count_observations_with_tags", f"{CONS}:_count_observations_for_scope", [("COUNT(*)", 4)])
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _count_observations_for_scope

    await _count_observations_for_scope(c, BANK, ["shared"])


@case("insert_observation", f"{STORE}/consolidation.py:insert_observation", [("INSERT INTO", _rows({"id": OBS}))])
async def _(c, b):
    await _store().insert_observation(
        conn=c, ops=b.ops, fq_table=_fq, bank_id=BANK, observation_id=OBS, text="Alice likes tea.",
        embedding="[0.1,0.2]", source_memory_ids=[F1, F2], tags=["shared"], event_date=T1, occurred_start=T1,
        occurred_end=T2, mentioned_at=T2, created_at=FROZEN,
    )


@case("rewrite_observation", f"{STORE}/consolidation.py:rewrite_observation")
async def _(c, b):
    await _store().rewrite_observation(
        conn=c, fq_table=_fq, bank_id=BANK, observation_id=str(OBS), text="Alice likes green tea.",
        embedding="[0.1,0.2]", source_memory_ids=[F1, F2, F3], tags=["shared"], bounds=_bounds(), previous=None,
    )


@case("fold_sources_into_observation", f"{STORE}/consolidation.py:fold_sources_into_observation", [("RETURNING id", OBS)])
async def _(c, b):
    await _store().fold_sources_into_observation(
        conn=c, fq_table=_fq, bank_id=BANK, observation_id=str(OBS), expected_text="Alice likes tea.",
        merged_text="Alice likes tea.", source_memory_ids=[F3], bounds=_bounds(), embeddings=None,
    )


@case("fold_observation_into_twin", f"{STORE}/consolidation.py:fold_observation_into_twin",
      [("SELECT source_memory_ids", _rows({"source_memory_ids": [F1, F2]})), ("FOR SHARE", _rows({"id": F1})),
       ("RETURNING t.id", TWIN)])
async def _(c, b):
    await _store().fold_observation_into_twin(
        conn=c, fq_table=_fq, bank_id=BANK, observation_id=str(OBS), observation_text="Alice likes tea.",
        twin_id=str(TWIN), twin_text="Alice drinks tea.", merged_text="Alice likes and drinks tea.", embeddings=None,
    )


@case("delete_observation_action", f"{CONS}:_execute_delete_action")
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _execute_delete_action

    await _execute_delete_action(c, BANK, str(OBS))


@case("observation_history_append", f"{CONS}:_append_observation_history")
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _append_observation_history, _ObservationHistorySnapshot

    import dataclasses

    fields = {f.name: None for f in dataclasses.fields(_ObservationHistorySnapshot)}
    fields.update({k: v for k, v in {"text": "Alice likes tea.", "proof_count": 2}.items() if k in fields})
    await _append_observation_history(c, BANK, str(OBS), _ObservationHistorySnapshot(**fields), 50)


@case("mark_consolidated", f"{STORE}/reads.py:mark_consolidated")
async def _(c, b):
    await _store().mark_consolidated(conn=c, fq_table=_fq, bank_id=BANK, unit_ids=[str(F1), str(F2)], when=FROZEN)


@case("mark_consolidated_failed", f"{STORE}/reads.py:mark_consolidated")
async def _(c, b):
    await _store().mark_consolidated(conn=c, fq_table=_fq, bank_id=BANK, unit_ids=[str(F1)], when=FROZEN, failed=True)


@case("mark_consolidated_requeue", f"{STORE}/reads.py:mark_consolidated")
async def _(c, b):
    await _store().mark_consolidated(conn=c, fq_table=_fq, bank_id=BANK, unit_ids=[str(F1)], when=None)


@case("persist_pending_refresh_tags", f"{CONS}:_persist_pending_refresh_tags",
      [("FOR UPDATE", _rows({"task_payload": '{"type": "consolidation", "pending_refresh_tags": ["b"]}'}))])
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _persist_pending_refresh_tags

    await _persist_pending_refresh_tags(c, str(OP), ["c", "a"])


@case("read_pending_refresh_tags", f"{CONS}:_read_pending_refresh_tags")
async def _(c, b):
    from hindsight_api.engine.consolidation.consolidator import _read_pending_refresh_tags

    await _read_pending_refresh_tags(b, str(OP))


# ---- render -------------------------------------------------------------------------------------


def _freeze():
    import importlib

    for mod in [
        "hindsight_api.engine.maintenance",
        "hindsight_api.engine.memory_engine",
        "hindsight_api.webhooks.manager",
        "hindsight_api.engine.consolidation.consolidator",
        "hindsight_api.worker.poller",
    ]:
        m = importlib.import_module(mod)
        if getattr(m, "datetime", None) is dt.datetime:
            m.datetime = _Frozen
    uuid.uuid4 = lambda: uuid.UUID(f"00000000-0000-4000-8000-{next(_UUIDS[0]):012x}")

    async def _no_sleep(*_a, **_k):
        return None

    import hindsight_api.engine.maintenance as maint

    maint.asyncio = type("A", (), {"sleep": staticmethod(_no_sleep), **{k: getattr(asyncio, k) for k in ("Event", "Lock")}})


class _Errors(logging.Handler):
    def __init__(self):
        super().__init__(logging.WARNING)
        self.records = []

    def emit(self, record):
        self.records.append(f"{record.levelname} {record.name}: {record.getMessage()}")


ERRORS = _Errors()
_UUIDS = [iter(())]


def _render(name, source, answers, fn):
    conn = _Conn(answers)
    _UUIDS[0] = iter(range(0x1000, 0x10000))
    ERRORS.records.clear()
    asyncio.run(fn(conn, _Backend(conn)))
    errors = [r for r in ERRORS.records if r.startswith("ERROR")]
    if errors or os.environ.get("RENDER_SQL_VERBOSE"):
        print(f"{name}: " + "; ".join(ERRORS.records), file=sys.stderr)
    if errors:
        raise SystemExit(f"render_sql_phase4: {name} logged an error")
    if not conn.calls:
        raise SystemExit(f"render_sql_phase4: {name} sent no SQL")
    out = [f"-- golden: {name}", f"-- source: hindsight_api/{source}"]
    for i, (method, sql, args) in enumerate(conn.calls, 1):
        out.append(f"-- statement {i} {method} {json.dumps(args, ensure_ascii=False, sort_keys=True)}")
        out.append(sql)
    return "\n".join(out) + "\n"


def _render_all():
    from hindsight_api import config as cfg

    for k in [k for k in os.environ if k.startswith("HINDSIGHT_API_")]:
        del os.environ[k]
    cfg.clear_config_cache()
    root = logging.getLogger()
    root.handlers[:] = [ERRORS]
    root.setLevel(logging.WARNING)
    _freeze()
    return {name: _render(name, *M[name]) for name in M}


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--check", action="store_true", help="compare a re-render with the committed files")
    ap.add_argument("--out", type=pathlib.Path, default=OUT)
    a = ap.parse_args()
    if len(M) < 45:
        sys.exit(f"render_sql_phase4: manifest has {len(M)} functions, the plan asks for at least 45")
    files = {f"{n}.sql": text for n, text in _render_all().items()}
    if a.check:
        on_disk = {p.name for p in a.out.glob("*.sql")}
        bad = sorted(on_disk ^ set(files))
        bad += sorted(n for n in files if n in on_disk and (a.out / n).read_text() != files[n])
        if bad:
            sys.exit(f"render_sql_phase4: {len(bad)} file(s) differ or are missing/extra: {', '.join(bad)}")
        print(f"render_sql_phase4: {len(files)} files, manifest {len(M)} functions, identical")
        return
    a.out.mkdir(parents=True, exist_ok=True)
    for p in a.out.glob("*.sql"):
        if p.name not in files:
            p.unlink()
    for n, text in files.items():
        (a.out / n).write_text(text)
    print(f"render_sql_phase4: wrote {len(files)} files to {a.out}")


if __name__ == "__main__":
    main()
