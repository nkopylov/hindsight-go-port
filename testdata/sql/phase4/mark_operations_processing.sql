-- golden: mark_operations_processing
-- source: hindsight_api/engine/db/ops_postgresql.py:PostgreSQLOps.mark_operations_processing
-- statement 1 execute ["worker-1", ["00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"]]

            UPDATE async_operations
            SET status = 'processing', worker_id = $1, claimed_at = now(), updated_at = now()
            WHERE operation_id = ANY($2)
            
