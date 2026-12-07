-- source: 07 §12 I9
-- phase: after-quiescence
SELECT p.operation_id, p.status
FROM async_operations p
WHERE p.operation_type = 'batch_retain' AND p.task_payload IS NULL AND p.status IN ('pending', 'processing')
  AND EXISTS (SELECT 1 FROM async_operations c
              WHERE c.result_metadata ->> 'parent_operation_id' = p.operation_id::text)
  AND NOT EXISTS (SELECT 1 FROM async_operations c
                  WHERE c.result_metadata ->> 'parent_operation_id' = p.operation_id::text
                    AND c.status IN ('pending', 'processing'))
ORDER BY p.operation_id
