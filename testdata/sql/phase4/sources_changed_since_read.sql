-- golden: sources_changed_since_read
-- source: hindsight_api/engine/consolidation/consolidator.py:_sources_changed_since_read
-- statement 1 fetch [["00000000-0000-4000-8000-0000000000f1", "00000000-0000-4000-8000-0000000000f2"], "bank-a"]
SELECT id, updated_at FROM public.memory_units WHERE id = ANY($1::uuid[]) AND bank_id = $2 FOR SHARE
