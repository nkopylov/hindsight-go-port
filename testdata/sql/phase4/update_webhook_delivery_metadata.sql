-- golden: update_webhook_delivery_metadata
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._update_webhook_delivery_metadata
-- statement 1 execute ["00000000-0000-4000-8000-000000000001", "{\"last_status_code\": 500, \"last_response_body\": \"upstream error\", \"last_attempt_at\": \"2026-03-14T12:00:00+00:00\"}"]
UPDATE public.async_operations SET result_metadata = $2::jsonb, updated_at = now() WHERE operation_id = $1
