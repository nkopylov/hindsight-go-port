-- golden: scan_active_schemas_routine
-- source: hindsight_api/worker/poller.py:WorkerPoller._scan_active_schemas
-- statement 1 fetchval ["public", "schemas_with_pending_work"]
SELECT EXISTS(SELECT 1 FROM pg_proc p JOIN pg_namespace n ON p.pronamespace = n.oid WHERE n.nspname = $1 AND p.proname = $2)
-- statement 2 fetch []
SELECT * FROM public.schemas_with_pending_work()
