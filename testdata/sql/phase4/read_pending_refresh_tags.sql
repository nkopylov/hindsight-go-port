-- golden: read_pending_refresh_tags
-- source: hindsight_api/engine/consolidation/consolidator.py:_read_pending_refresh_tags
-- statement 1 fetchrow ["00000000-0000-4000-8000-000000000001"]
SELECT task_payload FROM public.async_operations WHERE operation_id = $1
