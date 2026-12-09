-- golden: fold_sources_into_observation
-- source: hindsight_api/engine/memories/pg/consolidation.py:fold_sources_into_observation
-- statement 1 fetchval ["Alice likes tea.", ["00000000-0000-4000-8000-0000000000f3"], "00000000-0000-4000-8000-0000000000b1", "Alice likes tea.", {"datetime": "2026-03-01T09:30:00+00:00"}, {"datetime": "2026-03-01T09:30:00+00:00"}, {"datetime": "2026-03-02T10:45:00+00:00"}, {"datetime": "2026-03-02T10:45:00+00:00"}]

            UPDATE public.memory_units
            SET text = $1,
                source_memory_ids = (SELECT array_agg(DISTINCT e) FROM unnest(source_memory_ids || $2::uuid[]) e),
                proof_count = (SELECT count(DISTINCT e) FROM unnest(source_memory_ids || $2::uuid[]) e),
                event_date = LEAST(event_date, COALESCE($5, event_date)),
                occurred_start = LEAST(occurred_start, COALESCE($6, occurred_start)),
                occurred_end = GREATEST(occurred_end, COALESCE($7, occurred_end)),
                mentioned_at = GREATEST(mentioned_at, COALESCE($8, mentioned_at)),
                updated_at = now(),
            search_vector = to_tsvector('english'::regconfig, COALESCE($1, ''))
            WHERE id = $3::uuid AND text = $4
            RETURNING id
            
