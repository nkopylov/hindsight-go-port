-- golden: claim_consolidation_plain_excluding
-- source: hindsight_api/engine/db/ops_postgresql.py:PostgreSQLOps._claim_consolidation_plain
-- statement 1 fetch [["00000000-0000-4000-8000-000000000001"], 2]

                SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count, o.serialization_key, o.bank_id, o.created_at
                FROM async_operations o
                WHERE o.status = 'pending'
                  AND o.task_payload IS NOT NULL
                  AND o.operation_type = 'consolidation'
                  AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
                  AND o.operation_id != ALL($1::uuid[])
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
    
                ORDER BY o.created_at
                LIMIT $2
                FOR UPDATE SKIP LOCKED
                
