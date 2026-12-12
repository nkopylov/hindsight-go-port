-- golden: fetch_unconsolidated_scoped
-- source: hindsight_api/engine/consolidation/consolidator.py:_fetch_unconsolidated_rows
-- statement 1 fetch ["bank-a", ["world", "experience"], ["shared"], 40]

        SELECT 
    id, text, fact_type, context, document_id, chunk_id, tags, metadata,
    proof_count, event_date, occurred_start, occurred_end, mentioned_at,
    created_at, updated_at, source_memory_ids, consolidated_at, observation_scopes

        FROM public.memory_units
        WHERE bank_id = $1 AND consolidated_at IS NULL AND consolidation_failed_at IS NULL AND fact_type = ANY($2) AND tags @> $3::varchar[]
        ORDER BY created_at ASC, event_date, text COLLATE "C", chunk_id COLLATE "C"
        LIMIT $4
        
-- statement 2 fetch ["bank-a", ["world", "experience"], ["builtin-memory:user", "seed:a"], 40]

        SELECT 
    id, text, fact_type, context, document_id, chunk_id, tags, metadata,
    proof_count, event_date, occurred_start, occurred_end, mentioned_at,
    created_at, updated_at, source_memory_ids, consolidated_at, observation_scopes

        FROM public.memory_units
        WHERE bank_id = $1 AND consolidated_at IS NULL AND consolidation_failed_at IS NULL AND fact_type = ANY($2) AND tags @> $3::varchar[]
        ORDER BY created_at ASC, event_date, text COLLATE "C", chunk_id COLLATE "C"
        LIMIT $4
        
