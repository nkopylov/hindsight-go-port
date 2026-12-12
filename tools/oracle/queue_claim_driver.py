"""Python side of the claim driver (plan P4.7).

The engine driver of tools/pyoracle/drivers/retain.py plus worker_claim_batch: one claim cycle of
a WorkerPoller built as the API server builds it, with the given tasks counted in flight and none
started. Steps files name it with "py_driver": "tools/oracle/queue_claim_driver.py".
"""

import asyncio
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "pyoracle", "drivers"))

import retain  # noqa: E402


class Driver(retain.Driver):
    def __init__(self):
        super().__init__()
        self.pollers = {}

    def poller(self, worker_id):
        from hindsight_api.config import DEFAULT_DATABASE_SCHEMA, get_config
        from hindsight_api.worker.poller import WorkerPoller

        p = self.pollers.get(worker_id)
        if p is None:
            config = get_config()
            schema = None if config.database_schema == DEFAULT_DATABASE_SCHEMA else config.database_schema

            async def refuse(task):
                raise RuntimeError("the claim driver does not run tasks")

            e = self.engine
            p = WorkerPoller(
                backend=e._require_backend(),
                worker_id=worker_id,
                executor=refuse,
                poll_interval_ms=config.worker_poll_interval_ms,
                schema=schema,
                tenant_extension=e._tenant_extension,
                max_slots=config.worker_max_slots,
                slot_reservations=config.worker_slot_reservations,
                consolidation_bank_priority=config.worker_consolidation_bank_priority or None,
            )
            self.pollers[worker_id] = p
        return p

    async def op_worker_claim_batch(self, worker_id, in_flight=None):
        p = self.poller(worker_id)
        by_type = {k: int(v) for k, v in (in_flight or {}).items()}
        async with p._in_flight_lock:
            p._in_flight_by_type = dict(by_type)
            p._in_flight_count = sum(by_type.values())
        tasks = await p.claim_batch()
        return [
            {
                "operation_id": t.operation_id,
                "operation_type": t.task_dict.get("operation_type"),
                "bank_id": t.task_dict.get("bank_id"),
                "folded": list(t.folded_operation_ids or []),
            }
            for t in tasks
        ]


if __name__ == "__main__":
    retain.Driver = Driver
    sys.exit(asyncio.run(retain.main()))
