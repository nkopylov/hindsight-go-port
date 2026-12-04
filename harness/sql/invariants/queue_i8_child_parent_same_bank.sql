-- source: 07 §12 I8
SELECT c.operation_id, c.result_metadata ->> 'parent_operation_id' AS parent_operation_id
FROM async_operations c
LEFT JOIN async_operations p ON p.operation_id::text = c.result_metadata ->> 'parent_operation_id'
WHERE c.result_metadata ? 'parent_operation_id' AND (p.operation_id IS NULL OR p.bank_id <> c.bank_id)
ORDER BY c.operation_id
