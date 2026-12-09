-- golden: reconcile_orphaned_parents_childless
-- source: hindsight_api/worker/poller.py:WorkerPoller._reconcile_orphaned_parents
-- statement 1 fetch []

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
            
-- statement 2 fetchrow ["00000000-0000-4000-8000-0000000000aa"]
SELECT status FROM async_operations WHERE operation_id = $1 FOR UPDATE
-- statement 3 fetch ["bank-a", "{\"parent_operation_id\": \"00000000-0000-4000-8000-0000000000aa\"}"]

                            SELECT status, error_message FROM async_operations
                            WHERE bank_id = $1
                              AND result_metadata::jsonb @> $2::jsonb
                            
-- statement 4 execute ["00000000-0000-4000-8000-0000000000aa", "orphaned batch_retain parent: no child sub-batches were persisted (worker crashed mid-submission); resubmit the source documents"]

                                UPDATE async_operations
                                SET status = 'failed', error_message = $2,
                                    completed_at = now(), updated_at = now()
                                WHERE operation_id = $1
                                
