"""F6 (Q4.NoDoubleExecution): two processes with one worker id; the second one's startup recovery hands the
first one's live row back, and it is claimed and executed again while the first execution runs."""

import datetime as dt
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def main(scratch):
    async with rig.Rig(scratch) as r:
        bank = await r.bank()
        t = await r.submit_retain_items([{"content": "one", "document_id": "doc-1"}], bank)
        a = r.poller("host-a")
        a._worker_id = "host"
        c = await r.claim("host-a")
        e1 = await r.start("host-a", c[0])
        b = r.poller("host-b")
        b._worker_id = "host"
        started = (await r.sql("SELECT now() AT TIME ZONE 'UTC' AS t"))[0]["t"].replace(tzinfo=dt.timezone.utc)
        await b._run_recovery(started)
        row = await r.row(t)
        r.log(f"second process with worker id 'host' starts; its recovery leaves {rig.short(t)} {row['status']}")
        c2 = await r.claim("host-b")
        e2 = await r.start("host-b", c2[0]) if c2 else None
        double = e2 is not None and e2.op_id == e1.op_id and not e1.ended.is_set()
        if e2 is not None:
            await r.finish("host-b", c2[0], e2)
        await r.finish("host-a", c[0], e1)
        final = await r.row(t)
    return rig.result(
        "F6", ["Q4.NoDoubleExecution"], double, r,
        {"row_after_second_recovery": {"status": row["status"], "retry_count": row["retry_count"]},
         "bodies_of_one_operation_at_once": 2 if double else 1,
         "final": {"status": final["status"], "retry_count": final["retry_count"]}},
        "recover_own_tasks(claimed_before=start) matches rows by worker_id only (worker/poller.py:1610-1620); the "
        "first process claimed before the second started, so its live row is reset to 'pending' and claimed again",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
