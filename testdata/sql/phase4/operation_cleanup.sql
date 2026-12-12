-- golden: operation_cleanup
-- source: hindsight_api/engine/maintenance.py:MaintenanceLoop._run_operation_cleanup
-- statement 1 fetch [30]
SELECT * FROM "public".schemas_with_expired_operations($1)
-- statement 2 fetch [{"datetime": "2026-02-12T12:00:00+00:00"}, 500]
SELECT result_metadata FROM "public".async_operations
                WHERE operation_type IN ('export_documents', 'export_bank')
                  AND status IN ('completed', 'failed', 'cancelled')
                  AND updated_at < $1
                ORDER BY updated_at, operation_id
                LIMIT $2
-- statement 3 fetch [{"datetime": "2026-02-12T12:00:00+00:00"}, 500]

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
            
