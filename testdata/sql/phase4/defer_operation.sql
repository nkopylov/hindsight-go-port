-- golden: defer_operation
-- source: hindsight_api/worker/poller.py:WorkerPoller._defer_operation
-- statement 1 execute ["00000000-0000-4000-8000-000000000001", {"datetime": "2026-03-02T10:45:00+00:00"}, "{\"rate_limit_defer_count\": 1}"]

                UPDATE async_operations
                SET status = 'pending', next_retry_at = $2, worker_id = NULL, claimed_at = NULL,
                    updated_at = now(),
                    result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $3::jsonb
                WHERE operation_id = $1 AND status <> 'cancelled'
                
