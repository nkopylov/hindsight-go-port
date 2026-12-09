-- golden: lock_consolidation_write_set
-- source: hindsight_api/engine/memories/pg/consolidation.py:lock_consolidation_write_set
-- statement 1 fetch ["bank-a", ["00000000-0000-4000-8000-0000000000b1"]]

        SELECT 
    id, text, fact_type, context, document_id, chunk_id, tags, metadata,
    proof_count, event_date, occurred_start, occurred_end, mentioned_at,
    created_at, updated_at, source_memory_ids, consolidated_at, observation_scopes

        FROM public.memory_units
        WHERE bank_id = $1 AND id = ANY($2::uuid[])
        
-- statement 2 execute ["bank-a", ["00000000-0000-4000-8000-0000000000b1", "00000000-0000-4000-8000-0000000000f1", "00000000-0000-4000-8000-0000000000f2"]]
SELECT d.id FROM public.documents d WHERE d.bank_id = $1 AND d.id IN (SELECT mu.document_id FROM public.memory_units mu WHERE mu.bank_id = $1 AND mu.id = ANY($2::uuid[])) ORDER BY d.id FOR SHARE
-- statement 3 execute ["bank-a", ["00000000-0000-4000-8000-0000000000b1", "00000000-0000-4000-8000-0000000000f1", "00000000-0000-4000-8000-0000000000f2"]]
SELECT id FROM public.memory_units WHERE bank_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR NO KEY UPDATE
