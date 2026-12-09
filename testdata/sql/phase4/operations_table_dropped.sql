-- golden: operations_table_dropped
-- source: hindsight_api/worker/poller.py:WorkerPoller._operations_table_dropped
-- statement 1 fetchval []
SELECT 1 FROM "tenant_a".async_operations WHERE 1 = 0
