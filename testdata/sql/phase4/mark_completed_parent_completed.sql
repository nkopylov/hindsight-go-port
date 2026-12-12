-- golden: mark_completed_parent_completed
-- source: hindsight_api/worker/poller.py:WorkerPoller._mark_completed
-- statement 1 execute ["00000000-0000-4000-8000-000000000001"]

                    UPDATE async_operations
                    SET status = 'completed', error_message = NULL, completed_at = now(), updated_at = now()
                    WHERE operation_id = $1 AND status = 'processing'
                    
-- statement 2 fetchrow ["00000000-0000-4000-8000-000000000001"]
SELECT result_metadata, bank_id FROM async_operations WHERE operation_id = $1
-- statement 3 fetchrow ["00000000-0000-4000-8000-0000000000aa", "bank-a"]
SELECT operation_id FROM async_operations WHERE operation_id = $1 AND bank_id = $2 AND status <> 'cancelled' FOR UPDATE
-- statement 4 fetch ["bank-a", "{\"parent_operation_id\": \"00000000-0000-4000-8000-0000000000aa\"}"]

                SELECT status, error_message FROM async_operations
                WHERE bank_id = $1
                  AND result_metadata::jsonb @> $2::jsonb
                
-- statement 5 execute ["00000000-0000-4000-8000-0000000000aa"]

                    UPDATE async_operations
                    SET status = 'completed', error_message = NULL, updated_at = now(), completed_at = now()
                    WHERE operation_id = $1
                    
