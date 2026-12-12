-- golden: scan_active_schemas_by_exists
-- source: hindsight_api/worker/poller.py:WorkerPoller._scan_active_schemas
-- statement 1 fetchval ["public", "schemas_with_pending_work"]
SELECT EXISTS(SELECT 1 FROM pg_proc p JOIN pg_namespace n ON p.pronamespace = n.oid WHERE n.nspname = $1 AND p.proname = $2)
-- statement 2 fetchval []
SELECT EXISTS(SELECT 1 FROM async_operations WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1)
-- statement 3 fetchval []
SELECT EXISTS(SELECT 1 FROM "tenant_a".async_operations WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1)
