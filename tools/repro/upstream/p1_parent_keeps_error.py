"""P1: a batch parent set to 'completed' after its failed child is retried keeps the failure's error_message."""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def main(scratch):
    from hindsight_api.models import RequestContext

    async with rig.Rig(scratch, {"HINDSIGHT_API_WORKER_MAX_RETRIES": "0"}) as r:
        bank = await r.bank()
        sub = await r.engine.submit_async_retain(bank, [{"content": "alpha", "document_id": "doc-a"}],
                                                 request_context=RequestContext(internal=True))
        parent = str(sub["operation_id"])
        c = await r.claim("w1")
        child = c[0].operation_id
        e = await r.start("w1", c[0])
        await r.finish("w1", c[0], e, rig.transient())
        failed = await r.row(parent)
        r.log(f"child failed; parent {failed['status']}, error_message {failed['error_message']!r}")
        await r.retry_op(child, bank)
        c = await r.claim("w1")
        e = await r.start("w1", c[0])
        await r.finish("w1", c[0], e)
        child_row, parent_row = await r.row(child), await r.row(parent)
        r.log(f"child retried: {child_row['status']}; parent {parent_row['status']}, "
              f"error_message {parent_row['error_message']!r}")
        api = await r.get_status(parent, bank)
    ok = parent_row["status"] == "completed" and parent_row["error_message"]
    return rig.result(
        "P1", [], bool(ok), r,
        {"child": child_row["status"], "child_error_message": child_row["error_message"],
         "parent": parent_row["status"], "parent_error_message": parent_row["error_message"],
         "get_status": {"status": api.get("status"), "error_message": api.get("error_message")}},
        "_maybe_update_parent_operation sets status/result_metadata/completed_at but not error_message",
    )


if __name__ == "__main__":
    sys.exit(rig.run(main))
