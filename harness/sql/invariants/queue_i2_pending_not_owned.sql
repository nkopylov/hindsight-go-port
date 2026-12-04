-- source: 07 §12 I2; pending only, completed rows keep their owner (17 F9)
SELECT operation_id
FROM async_operations
WHERE status = 'pending' AND (worker_id IS NOT NULL OR claimed_at IS NOT NULL)
ORDER BY operation_id
