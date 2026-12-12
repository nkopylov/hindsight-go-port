-- golden: delete_observation_action
-- source: hindsight_api/engine/consolidation/consolidator.py:_execute_delete_action
-- statement 1 execute ["00000000-0000-4000-8000-0000000000b1", "bank-a"]
DELETE FROM public.memory_units WHERE id = $1 AND bank_id = $2 AND fact_type = 'observation'
-- statement 2 execute ["bank-a", "00000000-0000-4000-8000-0000000000b1"]
DELETE FROM public.observation_history WHERE bank_id = $1 AND observation_id = $2
