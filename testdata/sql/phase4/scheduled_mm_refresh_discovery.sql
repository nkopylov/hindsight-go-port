-- golden: scheduled_mm_refresh_discovery
-- source: hindsight_api/engine/maintenance.py:MaintenanceLoop._run_scheduled_mm_refresh
-- statement 1 fetch []
SELECT * FROM "public".mental_models_with_cron()
-- statement 2 fetchrow ["bank-a", "mm-1"]
SELECT id, tags, trigger, last_refreshed_at, last_memory_seen_at FROM public.mental_models WHERE bank_id = $1 AND id = $2
