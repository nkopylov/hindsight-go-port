-- golden: fetch_foldable_retain_peers
-- source: hindsight_api/engine/db/ops_postgresql.py:PostgreSQLOps.fetch_foldable_retain_peers
-- statement 1 fetch ["bank-a", "doc:d1", 7]

            SELECT operation_id, task_payload, retry_count,
                   CASE WHEN next_retry_at IS NULL OR next_retry_at <= NOW() THEN 1 ELSE 0 END AS ready
            FROM async_operations
            WHERE status = 'pending'
              AND task_payload IS NOT NULL
              AND operation_type = 'retain'
              AND bank_id = $1
              AND serialization_key = $2
            ORDER BY created_at, operation_id
            LIMIT $3
            FOR UPDATE SKIP LOCKED
            
