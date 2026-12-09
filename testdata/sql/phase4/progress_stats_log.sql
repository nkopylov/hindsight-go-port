-- golden: progress_stats_log
-- source: hindsight_api/worker/poller.py:WorkerPoller._log_progress_if_due
-- statement 1 fetchval ["public", "schemas_with_pending_work"]
SELECT EXISTS(SELECT 1 FROM pg_proc p JOIN pg_namespace n ON p.pronamespace = n.oid WHERE n.nspname = $1 AND p.proname = $2)
-- statement 2 fetchval []
SELECT EXISTS(SELECT 1 FROM async_operations WHERE status = 'pending' AND task_payload IS NOT NULL LIMIT 1)
-- statement 3 fetch []

                            SELECT
                                operation_type,
                                COUNT(*) AS total,
                                SUM(CASE WHEN task_payload IS NULL THEN 1 ELSE 0 END) AS payload_null,
                                SUM(CASE WHEN next_retry_at IS NOT NULL AND next_retry_at > now()
                                    THEN 1 ELSE 0 END) AS retry_blocked,
                                SUM(CASE WHEN worker_id IS NOT NULL THEN 1 ELSE 0 END) AS assigned
                            FROM async_operations
                            WHERE status = 'pending'
                            GROUP BY operation_type
                            
-- statement 4 fetch []

                            SELECT worker_id, COUNT(*) as count
                            FROM async_operations
                            WHERE status = 'processing'
                            GROUP BY worker_id
                            
-- statement 5 fetch []

                    SELECT
                        pid,
                        application_name,
                        wait_event_type,
                        wait_event,
                        state,
                        EXTRACT(EPOCH FROM (now() - query_start))::int AS age_s,
                        LEFT(query, 200) AS query
                    FROM pg_stat_activity
                    WHERE datname = current_database()
                      AND state IS NOT NULL
                      AND state != 'idle'
                      AND wait_event IS NOT NULL
                      AND wait_event_type NOT IN ('Activity', 'Client')
                    ORDER BY age_s DESC NULLS LAST
                    LIMIT 20
                    
