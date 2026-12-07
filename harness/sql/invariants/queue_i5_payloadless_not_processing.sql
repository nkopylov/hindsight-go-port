-- source: 07 §12 I5
SELECT operation_id
FROM async_operations
WHERE task_payload IS NULL AND status = 'processing'
ORDER BY operation_id
