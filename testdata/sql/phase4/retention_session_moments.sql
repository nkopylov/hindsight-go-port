-- golden: retention_session_moments
-- source: hindsight_api/engine/maintenance.py:MaintenanceLoop._purge_expired
-- statement 1 fetch ["session_moments", "at", 7]
SELECT * FROM "public".schemas_with_expired_rows($1, $2, $3)
-- statement 2 fetchval [{"datetime": "2026-03-07T12:00:00+00:00"}, 2000]

                    WITH expired AS (SELECT x.bank_id, x.session_id, x.seq FROM "public".session_moments x WHERE x.at < $1 ORDER BY x.at LIMIT $2 FOR UPDATE SKIP LOCKED), removed AS (DELETE FROM "public".session_moments t USING expired e WHERE t.bank_id = e.bank_id AND t.session_id = e.session_id AND t.seq = e.seq RETURNING 1)
                    SELECT count(*) FROM removed
                    
