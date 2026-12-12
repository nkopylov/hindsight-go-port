-- golden: count_observations_with_tags
-- source: hindsight_api/engine/consolidation/consolidator.py:_count_observations_for_scope
-- statement 1 fetchval ["bank-a", ["shared"]]
SELECT COUNT(*) FROM public.memory_units WHERE bank_id = $1 AND fact_type = 'observation' AND tags @> $2::varchar[]
