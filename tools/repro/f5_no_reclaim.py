"""F5 (Q5.Liveness): a row claimed by a worker that dies and never comes back stays 'processing' forever.

The worker w1 crashes while its body runs (its executor is gone without a terminal write); w2 is alive, runs its
startup recovery, reconciles and polls: nothing hands w1's row back.
"""

import asyncio
import datetime as dt
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def crash(r, worker_id):
    p = r.pollers[worker_id]
    for info in list(p._active_tasks.values()):
        info.bg_task.cancel()
    await asyncio.sleep(0.1)
    p._active_tasks.clear()
    r.log(f"{worker_id} crashes (executors gone, no terminal write)")


async def main(scratch):
    async with rig.Rig(scratch) as r:
        bank = await r.bank()
        t = await r.submit_retain_items([{"content": "one", "document_id": "doc-1"}], bank)
        c = await r.claim("w1")
        await r.start("w1", c[0])
        await crash(r, "w1")
        w2 = r.poller("w2")
        started = (await r.sql("SELECT now() AT TIME ZONE 'UTC' AS t"))[0]["t"].replace(tzinfo=dt.timezone.utc)
        await w2._run_recovery(started)
        r.log("w2 startup recovery (recover_own_tasks + reconcile) done")
        again = []
        for _ in range(3):
            again += await r.claim("w2")
        row = await r.row(t)
        ok = not again and row["status"] == "processing" and row["worker_id"] == "w1"
    return rig.result(
        "F5", ["Q5.Liveness"], ok, r,
        {"row_after_w2_recovery_and_polls": {"status": row["status"], "worker": row["worker_id"]},
         "w2_claims": [x.operation_id for x in again]},
        "recovery resets only the recovering worker's own rows (worker/poller.py:1580-1664, WHERE worker_id = $1); "
        "no code path reclaims another worker's 'processing' row, so it stays until w1's id starts again",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
