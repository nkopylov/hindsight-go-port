-- golden: mark_consolidated
-- source: hindsight_api/engine/memories/pg/reads.py:mark_consolidated
-- statement 1 execute [{"datetime": "2026-03-14T12:00:00+00:00"}, "bank-a", ["00000000-0000-4000-8000-0000000000f1", "00000000-0000-4000-8000-0000000000f2"]]

        UPDATE public.memory_units
        SET consolidated_at = $1, consolidation_outage_failures = NULL, consolidation_outage_at = NULL
        WHERE bank_id = $2 AND id = ANY($3::uuid[])
        
