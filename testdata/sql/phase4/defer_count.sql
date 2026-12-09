-- golden: defer_count
-- source: hindsight_api/worker/poller.py:WorkerPoller._defer_count
-- statement 1 fetchval ["00000000-0000-4000-8000-000000000001"]
SELECT result_metadata->>'append_conflict_defers' FROM async_operations WHERE operation_id = $1
