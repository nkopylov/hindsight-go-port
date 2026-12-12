-- golden: claim_tasks_priority
-- source: hindsight_api/engine/db/ops_postgresql.py:PostgreSQLOps.claim_tasks
-- statement 1 fetch [["prod-%", "vip-%"], 2]

            SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count, o.serialization_key, o.bank_id, o.created_at
            FROM async_operations o
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type = 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND 
        (NOT EXISTS (
            SELECT 1 FROM async_operations bank_peer
            WHERE bank_peer.bank_id = o.bank_id
              AND bank_peer.operation_type = 'consolidation'
              AND (
                  bank_peer.status = 'processing'
                  OR (bank_peer.status = 'pending'
                      AND bank_peer.task_payload IS NOT NULL
                      AND (bank_peer.next_retry_at IS NULL OR bank_peer.next_retry_at <= NOW())
                      AND (bank_peer.created_at < o.created_at
                           OR (bank_peer.created_at = o.created_at
                               AND bank_peer.operation_id < o.operation_id)))
              )
        ))
    
              AND bank_id LIKE ANY($1::text[])
            ORDER BY o.created_at
            LIMIT $2
            FOR UPDATE SKIP LOCKED
            
-- statement 2 fetch [["shadow-%", "prod-%", "vip-%"], ["00000000-0000-4000-8000-000000000001"], 1]

            SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count, o.serialization_key, o.bank_id, o.created_at
            FROM async_operations o
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type = 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND 
        (NOT EXISTS (
            SELECT 1 FROM async_operations bank_peer
            WHERE bank_peer.bank_id = o.bank_id
              AND bank_peer.operation_type = 'consolidation'
              AND (
                  bank_peer.status = 'processing'
                  OR (bank_peer.status = 'pending'
                      AND bank_peer.task_payload IS NOT NULL
                      AND (bank_peer.next_retry_at IS NULL OR bank_peer.next_retry_at <= NOW())
                      AND (bank_peer.created_at < o.created_at
                           OR (bank_peer.created_at = o.created_at
                               AND bank_peer.operation_id < o.operation_id)))
              )
        ))
     AND bank_id NOT LIKE ALL($1::text[]) AND o.operation_id != ALL($2::uuid[])
            ORDER BY o.created_at
            LIMIT $3
            FOR UPDATE SKIP LOCKED
            
-- statement 3 fetch [["shadow-%"], ["00000000-0000-4000-8000-000000000001"], 1]

            SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count, o.serialization_key, o.bank_id, o.created_at
            FROM async_operations o
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type = 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND 
        (NOT EXISTS (
            SELECT 1 FROM async_operations bank_peer
            WHERE bank_peer.bank_id = o.bank_id
              AND bank_peer.operation_type = 'consolidation'
              AND (
                  bank_peer.status = 'processing'
                  OR (bank_peer.status = 'pending'
                      AND bank_peer.task_payload IS NOT NULL
                      AND (bank_peer.next_retry_at IS NULL OR bank_peer.next_retry_at <= NOW())
                      AND (bank_peer.created_at < o.created_at
                           OR (bank_peer.created_at = o.created_at
                               AND bank_peer.operation_id < o.operation_id)))
              )
        ))
    
              AND bank_id LIKE ANY($1::text[]) AND o.operation_id != ALL($2::uuid[])
            ORDER BY o.created_at
            LIMIT $3
            FOR UPDATE SKIP LOCKED
            
-- statement 4 execute ["worker-1", ["00000000-0000-4000-8000-000000000001"]]

            UPDATE async_operations
            SET status = 'processing', worker_id = $1, claimed_at = now(), updated_at = now()
            WHERE operation_id = ANY($2)
            
