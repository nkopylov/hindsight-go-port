-- golden: insert_observation
-- source: hindsight_api/engine/memories/pg/consolidation.py:insert_observation
-- statement 1 fetchrow ["00000000-0000-4000-8000-0000000000b1", "bank-a", "Alice likes tea.", "[0.1,0.2]", ["00000000-0000-4000-8000-0000000000f1", "00000000-0000-4000-8000-0000000000f2"], ["shared"], {"datetime": "2026-03-01T09:30:00+00:00"}, {"datetime": "2026-03-01T09:30:00+00:00"}, {"datetime": "2026-03-02T10:45:00+00:00"}, {"datetime": "2026-03-02T10:45:00+00:00"}, 2]

            INSERT INTO public.memory_units (
                id, bank_id, text, fact_type, embedding, proof_count, source_memory_ids,
                tags, event_date, occurred_start, occurred_end, mentioned_at, search_vector
            )
            VALUES ($1, $2, $3, 'observation', $4::vector, $11, $5, $6, $7, $8, $9, $10, to_tsvector('english'::regconfig, COALESCE($3, '')))
            RETURNING id
        
