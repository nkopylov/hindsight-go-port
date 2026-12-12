-- golden: fold_observation_into_twin
-- source: hindsight_api/engine/memories/pg/consolidation.py:fold_observation_into_twin
-- statement 1 fetchrow ["00000000-0000-4000-8000-0000000000b1", "Alice likes tea."]

            SELECT source_memory_ids
            FROM public.memory_units
            WHERE id = $1::uuid AND text = $2
            
-- statement 2 fetch [["00000000-0000-4000-8000-0000000000f1", "00000000-0000-4000-8000-0000000000f2"], "bank-a"]
SELECT id FROM public.memory_units WHERE id = ANY($1::uuid[]) AND bank_id = $2 FOR SHARE
-- statement 3 fetchval ["Alice likes and drinks tea.", "00000000-0000-4000-8000-0000000000b2", "00000000-0000-4000-8000-0000000000b1", "Alice drinks tea.", "Alice likes tea.", ["00000000-0000-4000-8000-0000000000f1"]]

            UPDATE public.memory_units t
            SET text = $1,
                source_memory_ids = (
                    SELECT array_agg(DISTINCT e) FROM unnest(t.source_memory_ids || $6::uuid[]) e
                ),
                proof_count = (
                    SELECT count(DISTINCT e) FROM unnest(t.source_memory_ids || $6::uuid[]) e
                ),
                event_date = LEAST(t.event_date, COALESCE(u.event_date, t.event_date)),
                occurred_start = LEAST(t.occurred_start, COALESCE(u.occurred_start, t.occurred_start)),
                occurred_end = GREATEST(t.occurred_end, COALESCE(u.occurred_end, t.occurred_end)),
                mentioned_at = GREATEST(t.mentioned_at, COALESCE(u.mentioned_at, t.mentioned_at)),
                updated_at = now(),
            search_vector = to_tsvector('english'::regconfig, COALESCE($1, ''))
            FROM public.memory_units u
            WHERE t.id = $2::uuid AND u.id = $3::uuid AND t.text = $4 AND u.text = $5
            RETURNING t.id
            
