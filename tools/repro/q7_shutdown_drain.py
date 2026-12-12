"""Shutdown drain (Q7.NoDoubleExecution): a worker shuts down while an executor is inside its terminal write.

TLC trace: claim, Shutdown, the body ends with a retry write still to land, DrainEnd keeps that executor,
Release hands the row back, a second worker claims it while the first executor is still alive (and its late
retry write would then hit the second worker's row).

The repro holds the row lock from a harness transaction so the executor's _schedule_retry UPDATE waits, then
runs WorkerPoller.shutdown_graceful (drain 0.3 s): the drain cancels the executor, waits up to 5 s, and
release_own_tasks queues on the same lock. The lock is released once the executor task has ended (or after 6 s).
It checks whether the executor is still alive when the second worker's body starts and whether a late write of
the first executor lands on the second worker's row.
"""

import asyncio
import os
import sys
import time
import uuid

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def blocked_updates(r):
    rows = await r.sql(
        "SELECT pid, query FROM pg_stat_activity WHERE wait_event_type = 'Lock' "
        "AND query ILIKE '%UPDATE%async_operations%' ORDER BY query_start")
    out = []
    for x in rows:
        q = " ".join(x["query"].split())
        out.append("release_own_tasks" if "COALESCE(retry_count, 0) + 1" in q else
                   "_schedule_retry" if "retry_count = retry_count + 1" in q else q[:80])
    return out


async def wait_for(pred, timeout=10.0):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if await pred():
            return True
        await asyncio.sleep(0.02)
    return False


async def main(scratch):
    async with rig.Rig(scratch) as r:
        bank = await r.bank()
        t = await r.submit_retain_items([{"content": "one", "document_id": "doc-1"}], bank)
        c = await r.claim("w1")
        e1 = await r.start("w1", c[0])
        w1 = r.pollers["w1"]
        exec1 = w1._active_tasks[t].bg_task

        holding = asyncio.Event()
        let_go = asyncio.Event()

        async def hold_lock():
            async with r.engine._require_backend().acquire() as conn:
                async with conn.transaction():
                    await conn.fetch("SELECT 1 FROM async_operations WHERE operation_id = $1 FOR UPDATE",
                                     uuid.UUID(t))
                    holding.set()
                    await let_go.wait()

        locker = asyncio.create_task(hold_lock())
        await holding.wait()
        r.log("harness transaction holds the row lock (a slow terminal write)")
        e1.release(rig.transient())
        ok = await wait_for(lambda: _has_blocked(r, "_schedule_retry"))
        r.log("w1 executor: body ended with a transient error; its _schedule_retry UPDATE waits on the lock"
              if ok else "w1 executor: retry write not seen waiting")

        t0 = time.monotonic()
        shutdown = asyncio.create_task(w1.shutdown_graceful(timeout=0.3))
        await wait_for(lambda: _done(exec1), timeout=6.0)
        exec_end = round(time.monotonic() - t0, 2) if exec1.done() else None
        r.log(f"shutdown_graceful(0.3 s): w1 executor ended {exec_end} s after shutdown began"
              if exec_end is not None else "w1 executor still alive 6 s after shutdown began")
        pending_writes = await blocked_updates(r)
        r.log(f"UPDATEs waiting on the row lock: {pending_writes}")
        let_go.set()
        await locker
        await asyncio.wait_for(shutdown, 30)
        after = await r.row(t)
        landed = "_schedule_retry" if after["error_message"] else "release_own_tasks"
        r.log(f"shutdown done: row {after['status']}, worker {after['worker_id']}, retry_count {after['retry_count']}, "
              f"error_message {after['error_message']!r} (the write that landed: {landed})")
        if after["status"] == "pending" and after["worker_id"] is None:
            await r.tick(t)
        c2 = await r.claim("w2")
        e2 = await r.start("w2", c2[0]) if c2 else None
        alive_at_second = not exec1.done()
        await asyncio.sleep(1.0)
        during = await r.row(t)
        r.log(f"1 s into w2's run: row {during['status']}, worker {during['worker_id']}")
        late_write = e2 is not None and (during["status"] != "processing" or during["worker_id"] != "w2")
        if e2 is not None:
            await r.finish("w2", c2[0], e2)
        final = await r.row(t)
    double = alive_at_second or late_write
    return rig.result(
        "shutdown-drain", ["Q7.NoDoubleExecution"], double, r,
        {"executor_ended_after_s": exec_end, "executor_alive_when_second_body_started": alive_at_second,
         "late_write_on_second_claim": late_write, "updates_waiting_at_drain_end": pending_writes,
         "row_after_shutdown": {"status": after["status"], "worker": after["worker_id"],
                                "retry_count": after["retry_count"], "write_that_landed": landed},
         "final": {"status": final["status"], "retry_count": final["retry_count"]}},
        "the drain's cancel reaches the executor inside _write_terminal: CancelledError is a BaseException and "
        "escapes its `except Exception` retry loop (worker/poller.py:1525-1555), and asyncpg cancels the waiting "
        "UPDATE on the server, so the executor is gone before release_own_tasks runs; the row is handed back once "
        "and the second claim is the only execution. The model's DrainEnd keeps an executor in its terminal phase "
        "alive past the 5 s wait, which the code does not do",
    )


async def _has_blocked(r, needle):
    return any(needle in q for q in await blocked_updates(r))


async def _done(task):
    return task.done()


if __name__ == "__main__":
    sys.exit(rig.run(main))
