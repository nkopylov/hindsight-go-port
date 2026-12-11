-- Read-only queue and consolidation summary for status.sh and the local rehearsal. psql -At -F '<TAB>'
-- -v hours=24 -v go_worker=familyclaw-go; one "key<TAB>value" line per fact.
SELECT 'ops_total_' || status, count(*) FROM async_operations GROUP BY status ORDER BY status;

SELECT 'ops_failed_window', count(*) FROM async_operations
WHERE status = 'failed' AND updated_at > now() - interval '1 hour' * :hours;

SELECT 'ops_failed_window_' || operation_type, count(*) FROM async_operations
WHERE status = 'failed' AND updated_at > now() - interval '1 hour' * :hours
GROUP BY operation_type ORDER BY operation_type;

SELECT 'ops_pending_due', count(*) FROM async_operations
WHERE status = 'pending' AND (next_retry_at IS NULL OR next_retry_at <= now()) AND task_payload IS NOT NULL;

SELECT 'ops_pending_oldest_s', coalesce(floor(extract(epoch FROM now() - min(created_at)))::bigint, 0) FROM async_operations
WHERE status = 'pending' AND (next_retry_at IS NULL OR next_retry_at <= now()) AND task_payload IS NOT NULL;

SELECT 'ops_processing_' || coalesce(worker_id, '-'), count(*) FROM async_operations
WHERE status = 'processing' GROUP BY worker_id ORDER BY worker_id;

SELECT 'ops_processing_oldest_s_' || operation_type, floor(extract(epoch FROM now() - min(coalesce(claimed_at, updated_at))))::bigint
FROM async_operations WHERE status = 'processing' GROUP BY operation_type ORDER BY operation_type;

SELECT 'ops_done_window_' || CASE WHEN worker_id = :'go_worker' THEN 'go' ELSE 'python' END || '_' || operation_type, count(*)
FROM async_operations
WHERE status = 'completed' AND completed_at > now() - interval '1 hour' * :hours AND task_payload IS NOT NULL
GROUP BY 1 ORDER BY 1;

SELECT 'consolidation_backlog_' || bank_id, count(*) FROM memory_units
WHERE consolidated_at IS NULL AND fact_type IN ('experience', 'world')
GROUP BY bank_id ORDER BY bank_id;

SELECT 'consolidation_lag_s_' || bank_id, floor(extract(epoch FROM now() - min(created_at)))::bigint FROM memory_units
WHERE consolidated_at IS NULL AND consolidation_failed_at IS NULL AND fact_type IN ('experience', 'world')
GROUP BY bank_id ORDER BY bank_id;

SELECT 'mental_models_refresh_after_consolidation', count(*) FROM mental_models
WHERE (trigger->>'refresh_after_consolidation')::boolean;

SELECT 'consolidation_last_done_s_' || bank_id, floor(extract(epoch FROM now() - max(completed_at)))::bigint FROM async_operations
WHERE operation_type = 'consolidation' AND status = 'completed'
GROUP BY bank_id ORDER BY bank_id;
