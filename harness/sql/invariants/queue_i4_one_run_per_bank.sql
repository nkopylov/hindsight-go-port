-- source: 07 §12 I4
SELECT bank_id, operation_type, count(*) AS running
FROM async_operations
WHERE status = 'processing' AND operation_type IN ('consolidation', 'graph_maintenance')
GROUP BY 1, 2
HAVING count(*) > 1
ORDER BY 1, 2
