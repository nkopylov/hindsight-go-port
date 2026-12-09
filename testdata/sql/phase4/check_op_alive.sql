-- golden: check_op_alive
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._check_op_alive
-- statement 1 fetchrow ["00000000-0000-4000-8000-000000000001"]
SELECT status FROM public.async_operations WHERE operation_id = $1
