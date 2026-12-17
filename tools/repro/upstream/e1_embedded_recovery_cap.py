"""E1: with WORKER_MAX_RETRIES=10, the API's embedded poller still fails a crash-recovered task at retry_count 3.

The poller is built with the same arguments as api/http.py (no max_retries). A retain row is left 'processing' by
worker api-1 with retry_count 3 (three earlier transient errors), and api-1 "restarts": startup recovery runs.
"""

import datetime as dt
import os
import sys
import uuid

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rig  # noqa: E402


async def main(scratch):
    from hindsight_api.config import get_config
    from hindsight_api.worker.poller import WorkerPoller

    async with rig.Rig(scratch, {"HINDSIGHT_API_WORKER_MAX_RETRIES": "10"}) as r:
        bank = await r.bank()
        child = await r.submit_retain_items([{"content": "alpha", "document_id": "doc-a"}], bank)
        e = r.engine
        cfg = get_config()
        p = WorkerPoller(backend=e._require_backend(), worker_id="api-1", executor=e.execute_task,
                         poll_interval_ms=50, tenant_extension=e._tenant_extension, max_slots=2)
        await r.sql("UPDATE async_operations SET status = 'processing', worker_id = 'api-1', "
                    "claimed_at = now() - interval '1 minute', retry_count = 3 WHERE operation_id = $1",
                    uuid.UUID(child))
        before = await r.row(child)
        r.log(f"config.worker_max_retries = {cfg.worker_max_retries}; row {before['status']} by "
              f"{before['worker_id']} (the process died while running it), retry_count {before['retry_count']}")
        started = (await r.sql("SELECT now() AT TIME ZONE 'UTC' AS t"))[0]["t"].replace(tzinfo=dt.timezone.utc)
        await p._run_recovery(started)
        row = await r.row(child)
        r.log(f"after startup recovery: {row['status']}, {row['error_message']!r}")
    ok = row["status"] == "failed"
    return rig.result("E1", [], ok, r, {"configured": cfg.worker_max_retries,
                                         "row": {k: str(v) for k, v in row.items()}},
                      "WorkerPoller(max_retries=3) default; api/http.py does not pass config.worker_max_retries")


if __name__ == "__main__":
    sys.exit(rig.run(main))
