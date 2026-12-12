-- golden: count_unconsolidated_unscoped
-- source: hindsight_api/engine/consolidation/consolidator.py:_count_unconsolidated_rows
-- statement 1 fetchrow ["bank-a", ["world", "experience"], 100000]

        SELECT COUNT(*) AS c FROM (
            SELECT 1 FROM public.memory_units
            WHERE bank_id = $1 AND consolidated_at IS NULL AND consolidation_failed_at IS NULL AND fact_type = ANY($2)
            ORDER BY created_at
            LIMIT $3
        ) sub
        
