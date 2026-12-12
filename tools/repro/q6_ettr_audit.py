"""Q6 reachability audit of EngineTerminalThenRaise: can the engine write a terminal status and an exception
still reach a status write afterwards?

Static audit (paths relative to hindsight_api/; ME = engine/memory_engine.py, PO = worker/poller.py) and one
demonstration. The guards that would stop a second terminal write exclude only 'cancelled': `_mark_failed`
(PO:1007), `_schedule_retry` (PO:1138), `_defer_operation` (PO:1195), `_mark_operation_failed` (ME:5939). The
engine's own completion writes swallow their exceptions (ME:6035, ME:6229, ME:6259), so a raise after them has
to come from elsewhere.

Demonstration of path B: a retain whose absolute wall ceiling (2 s here) expires after the engine's completion
transaction committed but before the executor returned. The delay sits at the await that releases the
completion's pool connection (a harness wrapper around ME's `acquire_with_retry`, active only inside
`_mark_operation_completed`); the ceiling's CancelledError is a BaseException, escapes
`_mark_operation_completed`'s `except Exception`, and the poller fails the completed row.
"""

import asyncio
import contextlib
import contextvars
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402

PATHS = [
    {
        "path": "A file_convert_retain: completion, then submit_task raises",
        "reachable": True,
        "refs": ["ME:4806-4836 (INSERT of the retain op and UPDATE ... status = 'completed', one transaction)",
                 "ME:4841 self._task_backend.submit_task(...) (BrokerTaskBackend in API mode: a DB write that can raise)",
                 "ME:5402-5410 file_convert_retain -> _mark_operation_failed",
                 "ME:5936-5941 UPDATE ... status = 'failed' WHERE status <> 'cancelled' (completed -> failed)"],
        "transition": "C -> F",
        "prod": "no: file uploads (file_convert_retain) are not on the production path (D9)",
    },
    {
        "path": "B wall ceiling expires after the engine's completion commit",
        "reachable": True,
        "refs": ["PO:1271-1294 asyncio.timeout around the executor; expiry -> _WallTimeoutExceeded",
                 "ME:5340-5344 completion inside _dispatch_task; ME:5960-6036 _mark_operation_completed catches "
                 "Exception, not the ceiling's CancelledError",
                 "PO:1367-1378 -> _mark_all_failed; PO:1003-1008 UPDATE ... WHERE status <> 'cancelled' "
                 "(completed -> failed)"],
        "transition": "C -> F",
        "prod": "yes, but needs the ceiling (retain 3600 s absolute, consolidation 7200 s idle, refresh 300 s) to expire "
                "within the few awaits between the completion COMMIT and the executor's return",
    },
    {
        "path": "C engine completion, then RetryTaskAt/DeferOperation",
        "reachable": False,
        "refs": ["ME:5340-5359 nothing after the completion call raises; RetryTaskAt/DeferOperation are raised only "
                 "from the except clauses (ME:5348-5497), which run before any engine terminal write",
                 "ME:5440-5455 (supersede call at 5454): consolidation supersede writes 'cancelled' and returns normally"],
        "transition": "C -> P would need it",
        "prod": "-",
    },
    {
        "path": "D shutdown drain cancels after the engine's completion",
        "reachable": False,
        "refs": ["PO:2127-2141 cancellation escapes every `except Exception` (no status write), "
                 "PO:1609-1619 release_own_tasks resets only 'processing' rows"],
        "transition": "none",
        "prod": "-",
    },
]

IN_COMPLETION = contextvars.ContextVar("in_completion", default=False)


async def main(scratch):
    async with rig.Rig(scratch, {"HINDSIGHT_API_RETAIN_WALL_TIMEOUT": "2"}) as r:
        bank = await r.bank()
        from hindsight_api.engine import memory_engine as me

        seen = {}
        original_acquire = me.acquire_with_retry

        @contextlib.asynccontextmanager
        async def slow_release(*a, **k):
            async with original_acquire(*a, **k) as conn:
                yield conn
            if IN_COMPLETION.get():
                seen["after_commit"] = await r.status(op)
                r.log(f"engine completion committed: {rig.short(op)} {seen['after_commit']}; "
                      "the connection release is slow (3 s)")
                await asyncio.sleep(3)

        original_complete = r.engine._mark_operation_completed

        async def completion(operation_id):
            IN_COMPLETION.set(True)
            return await original_complete(operation_id)

        me.acquire_with_retry = slow_release
        r.engine._mark_operation_completed = completion
        op = await r.submit_retain_items([{"content": "one", "document_id": "doc-1"}], bank)
        c = await r.claim("w1")
        e = await r.start("w1", c[0])
        await r.finish("w1", c[0], e)
        me.acquire_with_retry = original_acquire
        final = await r.row(op)
        r.log(f"poller after the wall ceiling: {rig.short(op)} {final['status']} ({(final['error_message'] or '')[:70]})")
    demo = seen.get("after_commit") == "completed" and final["status"] == "failed"
    res = rig.result(
        "Q6-ETTR", ["Q6.AllowedTransitions"], demo, r,
        {"paths": PATHS, "demonstration_B": {"status_after_engine_commit": seen.get("after_commit"),
                                             "final_status": final["status"],
                                             "final_error": (final["error_message"] or "")[:200]}},
        "EngineTerminalThenRaise is reachable (paths A and B; B demonstrated): the second terminal write's guard "
        "excludes only 'cancelled', so a completed row becomes failed",
    )
    res["status"] = "reachable" if demo or any(p["reachable"] for p in PATHS) else "unreachable"
    return res


if __name__ == "__main__":
    sys.exit(rig.run(main))
