-- golden: retention_llm_requests
-- source: hindsight_api/engine/maintenance.py:MaintenanceLoop._purge_expired
-- statement 1 fetch ["llm_requests", "started_at", 1]
SELECT * FROM "public".schemas_with_expired_rows($1, $2, $3)
-- statement 2 fetchval [{"datetime": "2026-03-13T12:00:00+00:00"}, 2000]

                    WITH expired AS (
                        SELECT id FROM "public".llm_requests
                        WHERE started_at < $1
                        ORDER BY started_at
                        LIMIT $2
                        FOR UPDATE SKIP LOCKED
                    ), removed AS (
                        DELETE FROM "public".llm_requests t USING expired e WHERE t.id = e.id RETURNING 1
                    )
                    SELECT count(*) FROM removed
                    
