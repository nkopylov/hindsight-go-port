-- golden: delete_operation_record
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._delete_operation_record
-- statement 1 execute ["00000000-0000-4000-8000-000000000001"]
DELETE FROM public.async_operations WHERE operation_id = $1
