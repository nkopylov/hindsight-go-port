-- source: 07 §12 I7
SELECT operation_id, retry_count
FROM async_operations
WHERE retry_count < 0
ORDER BY operation_id
