-- source: plan phase 2 §2 item 5, P2.0; DV-09: with VECTOR_INDEX_MIN_ROWS >= 1e9 no per-bank index and no vector_index_maintenance operation
-- requires: lazy-vector-indexes
SELECT 'index' AS kind, c.relname::text AS name
FROM pg_index i
JOIN pg_class c ON c.oid = i.indexrelid
WHERE i.indrelid = 'memory_units'::regclass AND c.relname LIKE 'idx\_mu\_emb\_%'
UNION ALL
SELECT 'vector_index_maintenance', operation_id::text
FROM async_operations
WHERE operation_type = 'vector_index_maintenance'
ORDER BY 1, 2
