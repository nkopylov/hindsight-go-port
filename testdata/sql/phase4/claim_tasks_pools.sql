-- golden: claim_tasks_pools
-- source: hindsight_api/engine/db/ops_postgresql.py:PostgreSQLOps.claim_tasks
-- statement 1 fetch [2]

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
    
            ORDER BY o.created_at
            LIMIT $1
            FOR UPDATE SKIP LOCKED
            
-- statement 2 fetch ["retain", 1]

            SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count, o.serialization_key, o.bank_id, o.created_at
            FROM async_operations o
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type = $1
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND 
        (o.operation_type NOT IN ('graph_maintenance', 'consolidation') OR NOT EXISTS (
            SELECT 1 FROM async_operations bank_peer
            WHERE bank_peer.bank_id = o.bank_id
              AND bank_peer.operation_type = o.operation_type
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
    
              AND 
        (o.serialization_key IS NULL OR NOT EXISTS (
            SELECT 1 FROM async_operations doc_peer
            WHERE doc_peer.bank_id = o.bank_id
              AND doc_peer.serialization_key = o.serialization_key
              AND doc_peer.operation_type = o.operation_type
              AND (
                  doc_peer.status = 'processing'
                  OR (doc_peer.status = 'pending'
                      AND doc_peer.task_payload IS NOT NULL
                      AND (doc_peer.next_retry_at IS NULL OR doc_peer.next_retry_at <= NOW())
                      AND (doc_peer.created_at < o.created_at
                           OR (doc_peer.created_at = o.created_at
                               AND doc_peer.operation_id < o.operation_id)))
              )
        ))
    
            ORDER BY o.created_at
            LIMIT $2
            FOR UPDATE SKIP LOCKED
            
-- statement 3 fetch ["", ["00000000-0000-4000-8000-000000000001"], 3]

            WITH rot AS (
                SELECT o.operation_id, 0 AS tier, o.created_at
                FROM async_operations o
                WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type != 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND 
        (o.operation_type NOT IN ('graph_maintenance', 'consolidation') OR NOT EXISTS (
            SELECT 1 FROM async_operations bank_peer
            WHERE bank_peer.bank_id = o.bank_id
              AND bank_peer.operation_type = o.operation_type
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
    
              AND 
        (o.serialization_key IS NULL OR NOT EXISTS (
            SELECT 1 FROM async_operations doc_peer
            WHERE doc_peer.bank_id = o.bank_id
              AND doc_peer.serialization_key = o.serialization_key
              AND doc_peer.operation_type = o.operation_type
              AND (
                  doc_peer.status = 'processing'
                  OR (doc_peer.status = 'pending'
                      AND doc_peer.task_payload IS NOT NULL
                      AND (doc_peer.next_retry_at IS NULL OR doc_peer.next_retry_at <= NOW())
                      AND (doc_peer.created_at < o.created_at
                           OR (doc_peer.created_at = o.created_at
                               AND doc_peer.operation_id < o.operation_id)))
              )
        ))
     AND o.operation_id != ALL($2::uuid[])
                  AND o.bank_id > $1
                ORDER BY o.bank_id
                LIMIT 1
            ), fifo AS (
                SELECT o.operation_id, 1 AS tier, o.created_at
                FROM async_operations o
                WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type != 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND 
        (o.operation_type NOT IN ('graph_maintenance', 'consolidation') OR NOT EXISTS (
            SELECT 1 FROM async_operations bank_peer
            WHERE bank_peer.bank_id = o.bank_id
              AND bank_peer.operation_type = o.operation_type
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
    
              AND 
        (o.serialization_key IS NULL OR NOT EXISTS (
            SELECT 1 FROM async_operations doc_peer
            WHERE doc_peer.bank_id = o.bank_id
              AND doc_peer.serialization_key = o.serialization_key
              AND doc_peer.operation_type = o.operation_type
              AND (
                  doc_peer.status = 'processing'
                  OR (doc_peer.status = 'pending'
                      AND doc_peer.task_payload IS NOT NULL
                      AND (doc_peer.next_retry_at IS NULL OR doc_peer.next_retry_at <= NOW())
                      AND (doc_peer.created_at < o.created_at
                           OR (doc_peer.created_at = o.created_at
                               AND doc_peer.operation_id < o.operation_id)))
              )
        ))
     AND o.operation_id != ALL($2::uuid[])
                  AND NOT EXISTS (SELECT 1 FROM rot WHERE rot.operation_id = o.operation_id)
                ORDER BY o.created_at
                LIMIT $3
            ), cand AS (
                SELECT * FROM rot UNION ALL SELECT * FROM fifo
            )
            SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count,
                   o.serialization_key, o.bank_id, o.created_at, c.tier
            FROM cand c
            JOIN async_operations o ON o.operation_id = c.operation_id
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type != 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND 
        (o.operation_type NOT IN ('graph_maintenance', 'consolidation') OR NOT EXISTS (
            SELECT 1 FROM async_operations bank_peer
            WHERE bank_peer.bank_id = o.bank_id
              AND bank_peer.operation_type = o.operation_type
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
    
              AND 
        (o.serialization_key IS NULL OR NOT EXISTS (
            SELECT 1 FROM async_operations doc_peer
            WHERE doc_peer.bank_id = o.bank_id
              AND doc_peer.serialization_key = o.serialization_key
              AND doc_peer.operation_type = o.operation_type
              AND (
                  doc_peer.status = 'processing'
                  OR (doc_peer.status = 'pending'
                      AND doc_peer.task_payload IS NOT NULL
                      AND (doc_peer.next_retry_at IS NULL OR doc_peer.next_retry_at <= NOW())
                      AND (doc_peer.created_at < o.created_at
                           OR (doc_peer.created_at = o.created_at
                               AND doc_peer.operation_id < o.operation_id)))
              )
        ))
     AND o.operation_id != ALL($2::uuid[])
            ORDER BY c.tier, c.created_at
            LIMIT $3
            FOR UPDATE OF o SKIP LOCKED
            
-- statement 4 fetch [["00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"], 2]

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
                
-- statement 5 execute ["worker-1", ["00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"]]

            UPDATE async_operations
            SET status = 'processing', worker_id = $1, claimed_at = now(), updated_at = now()
            WHERE operation_id = ANY($2)
            
