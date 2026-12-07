-- source: 07 §12 I1
SELECT operation_id
FROM async_operations
WHERE status = 'processing' AND (worker_id IS NULL OR claimed_at IS NULL)
ORDER BY operation_id
