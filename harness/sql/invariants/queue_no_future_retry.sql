-- source: plan P0.9; under a frozen clock a pending row due later never runs (exact runs); held types (H-37) wait on purpose
-- phase: after-quiescence
SELECT operation_id, next_retry_at
FROM async_operations
WHERE status = 'pending' AND next_retry_at > current_setting('harness.now')::timestamptz
  AND operation_type <> ALL(string_to_array(coalesce(current_setting('harness.held_ops', true), ''), ','))
ORDER BY operation_id
