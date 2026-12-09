-- golden: schedule_retry
-- source: hindsight_api/worker/poller.py:WorkerPoller._schedule_retry
-- statement 1 execute ["00000000-0000-4000-8000-000000000001", {"datetime": "2026-03-02T10:45:00+00:00"}, "RuntimeError: boom", "{\"last_retry_error\": \"RuntimeError: boom\"}"]

                UPDATE async_operations
                SET status = 'pending', next_retry_at = $2, worker_id = NULL, claimed_at = NULL,
                    retry_count = retry_count + 1, error_message = $3, updated_at = now(),
                    result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $4::jsonb
                WHERE operation_id = $1 AND status <> 'cancelled'
                
