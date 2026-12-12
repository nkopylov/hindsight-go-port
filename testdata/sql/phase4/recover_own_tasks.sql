-- golden: recover_own_tasks
-- source: hindsight_api/worker/poller.py:WorkerPoller.recover_own_tasks
-- statement 1 fetch [{"datetime": "2026-03-01T09:30:00+00:00"}]

                    SELECT operation_id, task_payload, result_metadata
                    FROM async_operations
                    WHERE status = 'processing'
                      AND result_metadata ? 'batch_id'
                      AND task_payload IS NOT NULL
                      AND (claimed_at IS NULL OR claimed_at < $1)
                    
-- statement 2 execute ["worker-1", 3, {"datetime": "2026-03-01T09:30:00+00:00"}]

                UPDATE async_operations
                SET status = 'pending', worker_id = NULL, claimed_at = NULL,
                    retry_count = COALESCE(retry_count, 0) + 1, updated_at = now()
                WHERE status = 'processing' AND worker_id = $1
                  AND result_metadata->>'batch_id' IS NULL
                  AND COALESCE(retry_count, 0) < $2
                  AND (claimed_at IS NULL OR claimed_at < $3)
                
-- statement 3 fetch ["worker-1", 3, {"datetime": "2026-03-01T09:30:00+00:00"}]

                UPDATE async_operations
                SET status = 'failed', worker_id = NULL, claimed_at = NULL,
                    error_message = 'exceeded max recovery attempts (retry_count >= 3)',
                    completed_at = now(), updated_at = now()
                WHERE status = 'processing' AND worker_id = $1
                  AND result_metadata->>'batch_id' IS NULL
                  AND COALESCE(retry_count, 0) >= $2
                  AND (claimed_at IS NULL OR claimed_at < $3)
                RETURNING operation_id
                
-- statement 4 fetch []

            SELECT parent.operation_id, parent.bank_id
            FROM async_operations parent
            WHERE parent.operation_type = 'batch_retain'
              AND parent.status = 'pending'
              AND parent.task_payload IS NULL
              AND NOT EXISTS (
                  SELECT 1
                  FROM async_operations child
                  WHERE child.bank_id = parent.bank_id
                    AND child.result_metadata->>'parent_operation_id' = parent.operation_id::text
                    AND child.status NOT IN ('completed', 'failed')
              )
            
