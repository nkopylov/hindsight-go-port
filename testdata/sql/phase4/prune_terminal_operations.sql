-- golden: prune_terminal_operations
-- source: hindsight_api/engine/db/ops_postgresql.py:PostgreSQLOps.prune_terminal_operations
-- statement 1 fetch [{"datetime": "2026-03-01T09:30:00+00:00"}, 500]

            SELECT candidate_operation.operation_id
            FROM "public".async_operations candidate_operation
            WHERE candidate_operation.status IN ('completed', 'failed', 'cancelled')
              AND candidate_operation.updated_at < $1
              AND (
                  candidate_operation.status = 'cancelled'
                  OR NOT EXISTS (
                      SELECT 1
                      FROM "public".async_operations parent
                      WHERE parent.operation_id = CASE
                          WHEN candidate_operation.result_metadata->>'parent_operation_id'
                              ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                          THEN (candidate_operation.result_metadata->>'parent_operation_id')::uuid
                          ELSE NULL
                      END
                        AND parent.bank_id = candidate_operation.bank_id
                  )
              )
            ORDER BY candidate_operation.updated_at, candidate_operation.operation_id
            LIMIT $2
            FOR UPDATE OF candidate_operation SKIP LOCKED
            
-- statement 2 execute [["00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"], {"datetime": "2026-03-01T09:30:00+00:00"}]

            UPDATE "public".async_operations parent
            SET status = 'cancelled',
                updated_at = now(),
                completed_at = COALESCE(parent.completed_at, now()),
                error_message = COALESCE(
                    parent.error_message,
                    'Cancelled because a child operation was cancelled'
                )
            WHERE parent.status = 'pending'
              AND EXISTS (
                  SELECT 1
                  FROM "public".async_operations candidate_operation
                  WHERE candidate_operation.operation_id = ANY($1)
                    AND candidate_operation.status = 'cancelled'
                    AND candidate_operation.updated_at < $2
                    AND candidate_operation.bank_id = parent.bank_id
                    AND parent.operation_id = CASE
                        WHEN candidate_operation.result_metadata->>'parent_operation_id'
                            ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                        THEN (candidate_operation.result_metadata->>'parent_operation_id')::uuid
                        ELSE NULL
                    END
              )
            
-- statement 3 fetch [["00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"], {"datetime": "2026-03-01T09:30:00+00:00"}]

            DELETE FROM "public".async_operations
            WHERE operation_id = ANY($1)
              AND status IN ('completed', 'failed', 'cancelled')
              AND updated_at < $2
            RETURNING operation_id
            
