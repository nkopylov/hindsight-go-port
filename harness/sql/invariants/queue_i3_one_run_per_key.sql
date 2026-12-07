-- source: 07 §12 I3
SELECT bank_id, operation_type, serialization_key, count(*) AS running
FROM async_operations
WHERE status = 'processing' AND serialization_key IS NOT NULL
GROUP BY 1, 2, 3
HAVING count(*) > 1
ORDER BY 1, 2, 3
