-- source: plan P0.9; under a frozen clock a pending row due later never runs (exact runs)
-- phase: after-quiescence
SELECT operation_id, next_retry_at
FROM async_operations
WHERE status = 'pending' AND next_retry_at > current_setting('harness.now')::timestamptz
ORDER BY operation_id
