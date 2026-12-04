-- source: 07 §12 I6
SELECT operation_id
FROM async_operations
WHERE status = 'completed' AND (completed_at IS NULL OR error_message IS NOT NULL)
ORDER BY operation_id
