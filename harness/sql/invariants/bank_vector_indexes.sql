-- source: 03 §2.2, §11 item 10; eager per-bank indexes exist only with VECTOR_INDEX_MIN_ROWS=0
-- requires: vector-indexes
WITH want AS (
    SELECT b.bank_id, k.fact_type,
           format('idx_mu_emb_%s_%s', k.suffix, left(replace(b.internal_id::text, '-', ''), 16)) AS name
    FROM banks b
    CROSS JOIN (VALUES ('world', 'worl'), ('experience', 'expr'), ('observation', 'obsv')) AS k(fact_type, suffix)
), have AS (
    SELECT c.relname::text AS name, pg_get_indexdef(c.oid) AS def, i.indisvalid AS valid
    FROM pg_index i
    JOIN pg_class c ON c.oid = i.indexrelid
    WHERE i.indrelid = 'memory_units'::regclass AND c.relname LIKE 'idx\_mu\_emb\_%'
)
SELECT coalesce(w.name, h.name) AS index_name, w.bank_id,
       CASE WHEN h.name IS NULL THEN 'missing'
            WHEN w.name IS NULL THEN 'no such bank'
            WHEN NOT h.valid THEN 'invalid'
            ELSE 'definition' END AS problem
FROM want w
FULL JOIN have h ON h.name = w.name
WHERE w.name IS NULL OR h.name IS NULL OR NOT h.valid
   OR substring(h.def FROM ' USING .*$') <> format(
        ' USING hnsw (embedding vector_cosine_ops) WHERE ((fact_type = %L::text) AND (bank_id = %L::text))',
        w.fact_type, w.bank_id)
ORDER BY 1
