-- golden: mark_consolidated_requeue
-- source: hindsight_api/engine/memories/pg/reads.py:mark_consolidated
-- statement 1 execute [null, "bank-a", ["00000000-0000-4000-8000-0000000000f1"]]

        UPDATE public.memory_units
        SET consolidated_at = $1
        WHERE bank_id = $2 AND id = ANY($3::uuid[]) AND fact_type IN ('experience', 'world')
        
