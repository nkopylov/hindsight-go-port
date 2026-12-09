-- golden: recover_batch_operations
-- source: hindsight_api/worker/poller.py:WorkerPoller._recover_batch_operations
-- statement 1 fetch [{"datetime": "2026-03-01T09:30:00+00:00"}]

                    SELECT operation_id, task_payload, result_metadata
                    FROM async_operations
                    WHERE status = 'processing'
                      AND result_metadata ? 'batch_id'
                      AND task_payload IS NOT NULL
                      AND (claimed_at IS NULL OR claimed_at < $1)
                    
-- statement 2 execute ["00000000-0000-4000-8000-000000000001", {"datetime": "2026-03-01T09:30:00+00:00"}]

                        UPDATE async_operations
                        SET status = 'pending', worker_id = NULL, claimed_at = NULL, updated_at = now()
                        WHERE operation_id = $1 AND status = 'processing'
                          AND (claimed_at IS NULL OR claimed_at < $2)
                        
