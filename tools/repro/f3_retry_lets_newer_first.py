"""F3 (Q3.KeyFIFO): an older append waiting out its retry backoff lets a newer append of the same document run first."""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def main(scratch):
    async with rig.Rig(scratch) as r:
        bank = await r.bank()
        t1 = await r.submit_append("doc-1", "turn 1", bank)
        c = await r.claim("w1")
        e = await r.start("w1", c[0])
        t2 = await r.submit_append("doc-1", "turn 2", bank)
        await r.finish("w1", c[0], e, rig.transient())
        row1 = await r.row(t1)
        r.log(f"{rig.short(t1)} after the transient error: {row1['status']}, retry_count {row1['retry_count']}, "
              f"next_retry_at in the future")
        c2 = await r.claim("w1")
        ran = []
        if c2:
            e2 = await r.start("w1", c2[0])
            ran.append(c2[0].operation_id)
            older = await r.row(t1)
            await r.finish("w1", c2[0], e2)
        ok = ran == [t2] and older["status"] == "pending"
        final = {"t1": await r.row(t1), "t2": await r.row(t2)}
    return rig.result(
        "F3", ["Q3.KeyFIFO"], ok, r,
        {
            "claimed_while_t1_waits": [rig.short(x) for x in ran],
            "t1_while_t2_runs": {"status": older["status"], "retry_count": older["retry_count"]} if ran else None,
            "final": {k: {"status": v["status"], "retry_count": v["retry_count"]} for k, v in final.items()},
        },
        "the key predicate only counts an older pending peer whose next_retry_at has passed (engine/db/ops.py:91-155), "
        "so the younger append of the same document is claimed and committed before the older one",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
