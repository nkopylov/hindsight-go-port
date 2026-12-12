-- golden: write_operation_progress
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._write_operation_progress
-- statement 1 execute ["00000000-0000-4000-8000-000000000001", "{\"progress\": {\"stage\": \"consolidating\", \"at\": \"2026-03-14T12:00:00+00:00\", \"processed\": 8, \"total\": 20, \"detail\": {\"batches\": 1}}}"]
UPDATE public.async_operations SET result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $2::jsonb, updated_at = now() WHERE operation_id = $1
