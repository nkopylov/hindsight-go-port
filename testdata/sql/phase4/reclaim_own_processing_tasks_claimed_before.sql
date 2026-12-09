-- golden: reclaim_own_processing_tasks_claimed_before
-- source: hindsight_api/worker/poller.py:WorkerPoller._reclaim_own_processing_tasks
-- statement 1 execute ["worker-1", 3, {"datetime": "2026-03-01T09:30:00+00:00"}]

                UPDATE async_operations
                SET status = 'pending', worker_id = NULL, claimed_at = NULL,
                    retry_count = COALESCE(retry_count, 0) + 1, updated_at = now()
                WHERE status = 'processing' AND worker_id = $1
                  AND result_metadata->>'batch_id' IS NULL
                  AND COALESCE(retry_count, 0) < $2
                  AND (claimed_at IS NULL OR claimed_at < $3)
                
-- statement 2 fetch ["worker-1", 3, {"datetime": "2026-03-01T09:30:00+00:00"}]

                UPDATE async_operations
                SET status = 'failed', worker_id = NULL, claimed_at = NULL,
                    error_message = 'exceeded max recovery attempts (retry_count >= 3)',
                    completed_at = now(), updated_at = now()
                WHERE status = 'processing' AND worker_id = $1
                  AND result_metadata->>'batch_id' IS NULL
                  AND COALESCE(retry_count, 0) >= $2
                  AND (claimed_at IS NULL OR claimed_at < $3)
                RETURNING operation_id
                
