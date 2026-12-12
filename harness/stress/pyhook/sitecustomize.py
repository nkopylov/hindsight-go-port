# RP4-1 (plan phase 4 §6.2, gate G4.8): with HSSTRESS_EXEC_LOG_URL set, every MemoryEngine.execute_task
# call is recorded in harness._exec_log (operation ids, worker, pid, start and end on the database clock).
# The class is patched right after hindsight_api.engine.memory_engine is imported; nothing else changes.
import importlib.abc
import importlib.machinery
import os
import sys

_TARGET = "hindsight_api.engine.memory_engine"
_URL = os.environ.get("HSSTRESS_EXEC_LOG_URL", "")


def _patch(module):
    import asyncpg

    engine_cls = module.MemoryEngine
    original = engine_cls.execute_task
    worker = os.environ.get("HSSTRESS_WORKER", "")
    pid = os.getpid()

    async def _log(sql, *args):
        conn = await asyncpg.connect(_URL)
        try:
            return await conn.fetchval(sql, *args)
        finally:
            await conn.close()

    async def execute_task(self, task_dict):
        ids = [str(task_dict["operation_id"])] if task_dict.get("operation_id") else []
        for m in task_dict.get("_fold_members") or []:
            oid = str(m.get("operation_id"))
            if oid not in ids:
                ids.append(oid)
        seq = None
        try:
            seq = await _log(
                "INSERT INTO harness._exec_log (operation_ids, operation_type, worker_id, pid, side, started_at) "
                "VALUES ($1::uuid[], $2, $3, $4, 'python', clock_timestamp()) RETURNING seq",
                ids,
                str(task_dict.get("type") or ""),
                worker,
                pid,
            )
        except Exception as e:  # noqa: BLE001
            print(f"hsstress exec log start: {e}", file=sys.stderr)
        outcome = "error"
        try:
            result = await original(self, task_dict)
            outcome = "ok"
            return result
        finally:
            if seq is not None:
                try:
                    await _log(
                        "UPDATE harness._exec_log SET ended_at = clock_timestamp(), outcome = $2 "
                        "WHERE seq = $1 RETURNING seq",
                        seq,
                        outcome,
                    )
                except BaseException as e:  # noqa: BLE001
                    print(f"hsstress exec log end: {e}", file=sys.stderr)

    engine_cls.execute_task = execute_task


class _Loader(importlib.abc.Loader):
    def __init__(self, inner):
        self._inner = inner

    def create_module(self, spec):
        return self._inner.create_module(spec)

    def exec_module(self, module):
        self._inner.exec_module(module)
        _patch(module)


class _Finder(importlib.abc.MetaPathFinder):
    def find_spec(self, name, path, target=None):
        if name != _TARGET:
            return None
        spec = importlib.machinery.PathFinder.find_spec(name, path, target)
        if spec is not None and spec.loader is not None:
            spec.loader = _Loader(spec.loader)
        return spec


if _URL:
    sys.meta_path.insert(0, _Finder())
