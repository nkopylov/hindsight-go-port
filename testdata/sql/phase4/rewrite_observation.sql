-- golden: rewrite_observation
-- source: hindsight_api/engine/memories/pg/consolidation.py:rewrite_observation
-- statement 1 execute ["Alice likes green tea.", "[0.1,0.2]", ["00000000-0000-4000-8000-0000000000f1", "00000000-0000-4000-8000-0000000000f2", "00000000-0000-4000-8000-0000000000f3"], 3, "00000000-0000-4000-8000-0000000000b1", {"datetime": "2026-03-01T09:30:00+00:00"}, {"datetime": "2026-03-01T09:30:00+00:00"}, {"datetime": "2026-03-02T10:45:00+00:00"}, {"datetime": "2026-03-02T10:45:00+00:00"}, ["shared"]]

            UPDATE public.memory_units
            SET text = $1,
                embedding = $2::vector,
                source_memory_ids = $3,
                proof_count = $4,
                tags = $10,
                updated_at = now(),
                event_date = COALESCE(LEAST(event_date, COALESCE($6, event_date)), $6),
                occurred_start = COALESCE(LEAST(occurred_start, COALESCE($7, occurred_start)), $7),
                occurred_end = COALESCE(GREATEST(occurred_end, COALESCE($8, occurred_end)), $8),
                mentioned_at = COALESCE(GREATEST(mentioned_at, COALESCE($9, mentioned_at)), $9),
            search_vector = to_tsvector('english'::regconfig, COALESCE($1, ''))
            WHERE id = $5
            
