-- golden: release_own_tasks
-- source: hindsight_api/worker/poller.py:WorkerPoller.release_own_tasks
-- statement 1 execute ["worker-1"]

                    UPDATE async_operations
                    SET status = 'pending', worker_id = NULL, claimed_at = NULL, updated_at = now()
                    WHERE status = 'processing' AND worker_id = $1
                      AND result_metadata->>'batch_id' IS NULL
                    
