-- golden: retention_session_turns
-- source: hindsight_api/engine/maintenance.py:MaintenanceLoop._purge_expired_sessions
-- statement 1 fetch ["session_turns", "created_at", 1]
SELECT * FROM "public".schemas_with_expired_rows($1, $2, $3)
-- statement 2 fetch []
SELECT bank_id, config FROM "public".banks WHERE config IS NOT NULL AND config::text ILIKE '%session_retention_days%'
-- statement 3 fetchval [{"datetime": "2026-03-07T12:00:00+00:00"}, 2000, ["bank-a"]]

                    WITH expired AS (SELECT x.bank_id, x.session_id, x.seq FROM "public".session_turns x WHERE x.created_at < $1 AND EXISTS (SELECT 1 FROM "public".sessions s WHERE s.bank_id = x.bank_id AND s.session_id = x.session_id AND (x.seq <= s.saved_seq OR s.settings->>'document' = 'false')) AND NOT (x.bank_id = ANY($3::text[])) ORDER BY x.created_at LIMIT $2 FOR UPDATE SKIP LOCKED), removed AS (DELETE FROM "public".session_turns t USING expired e WHERE t.bank_id = e.bank_id AND t.session_id = e.session_id AND t.seq = e.seq RETURNING 1)
                    SELECT count(*) FROM removed
                    
-- statement 4 fetchval [{"datetime": "2026-03-11T12:00:00+00:00"}, 2000, ["bank-a"]]

                    WITH expired AS (SELECT x.bank_id, x.session_id, x.seq FROM "public".session_turns x WHERE x.created_at < $1 AND EXISTS (SELECT 1 FROM "public".sessions s WHERE s.bank_id = x.bank_id AND s.session_id = x.session_id AND (x.seq <= s.saved_seq OR s.settings->>'document' = 'false')) AND x.bank_id = ANY($3::text[]) ORDER BY x.created_at LIMIT $2 FOR UPDATE SKIP LOCKED), removed AS (DELETE FROM "public".session_turns t USING expired e WHERE t.bank_id = e.bank_id AND t.session_id = e.session_id AND t.seq = e.seq RETURNING 1)
                    SELECT count(*) FROM removed
                    
