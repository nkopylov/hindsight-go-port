-- golden: lock_observation_tags
-- source: hindsight_api/engine/memories/pg/consolidation.py:lock_observation_tags
-- statement 1 fetchrow ["00000000-0000-4000-8000-0000000000b1", "bank-a"]
SELECT tags FROM public.memory_units WHERE id = $1 AND bank_id = $2 FOR NO KEY UPDATE
