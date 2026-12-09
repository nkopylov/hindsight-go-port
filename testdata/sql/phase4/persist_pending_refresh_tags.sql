-- golden: persist_pending_refresh_tags
-- source: hindsight_api/engine/consolidation/consolidator.py:_persist_pending_refresh_tags
-- statement 1 fetchrow ["00000000-0000-4000-8000-000000000001"]
SELECT task_payload FROM public.async_operations WHERE operation_id = $1 FOR UPDATE
-- statement 2 execute ["{\"type\": \"consolidation\", \"pending_refresh_tags\": [\"a\", \"b\", \"c\"]}", "00000000-0000-4000-8000-000000000001"]
UPDATE public.async_operations SET task_payload = $1::jsonb, updated_at = now() WHERE operation_id = $2
