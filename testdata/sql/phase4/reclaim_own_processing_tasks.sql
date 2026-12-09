-- golden: reclaim_own_processing_tasks
-- source: hindsight_api/worker/poller.py:WorkerPoller._reclaim_own_processing_tasks
-- statement 1 execute ["worker-1", 3]

                UPDATE async_operations
                SET status = 'pending', worker_id = NULL, claimed_at = NULL,
                    retry_count = COALESCE(retry_count, 0) + 1, updated_at = now()
                WHERE status = 'processing' AND worker_id = $1
                  AND result_metadata->>'batch_id' IS NULL
                  AND COALESCE(retry_count, 0) < $2
                  
                
-- statement 2 fetch ["worker-1", 3]

                UPDATE async_operations
                SET status = 'failed', worker_id = NULL, claimed_at = NULL,
                    error_message = 'exceeded max recovery attempts (retry_count >= 3)',
                    completed_at = now(), updated_at = now()
                WHERE status = 'processing' AND worker_id = $1
                  AND result_metadata->>'batch_id' IS NULL
                  AND COALESCE(retry_count, 0) >= $2
                  
                RETURNING operation_id
                
-- statement 3 fetchrow ["00000000-0000-4000-8000-000000000001"]
SELECT result_metadata, bank_id FROM async_operations WHERE operation_id = $1
-- statement 4 fetchrow ["00000000-0000-4000-8000-0000000000aa", "bank-a"]
SELECT operation_id FROM async_operations WHERE operation_id = $1 AND bank_id = $2 AND status <> 'cancelled' FOR UPDATE
-- statement 5 fetch ["bank-a", "{\"parent_operation_id\": \"00000000-0000-4000-8000-0000000000aa\"}"]

                SELECT status, error_message FROM async_operations
                WHERE bank_id = $1
                  AND result_metadata::jsonb @> $2::jsonb
                
-- statement 6 execute ["00000000-0000-4000-8000-0000000000aa", "boom"]

                    UPDATE async_operations
                    SET status = 'failed', error_message = $2, updated_at = now()
                    WHERE operation_id = $1
                    
