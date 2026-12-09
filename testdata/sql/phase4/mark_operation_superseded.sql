-- golden: mark_operation_superseded
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._mark_operation_superseded
-- statement 1 execute ["00000000-0000-4000-8000-000000000001", "RuntimeError: boom", "{\"superseded_by\": \"00000000-0000-4000-8000-000000000002\"}"]
UPDATE public.async_operations SET status = 'cancelled', error_message = $2, updated_at = NOW(), completed_at = NOW(), result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $3::jsonb WHERE operation_id = $1 AND status NOT IN ('completed', 'failed', 'cancelled')
