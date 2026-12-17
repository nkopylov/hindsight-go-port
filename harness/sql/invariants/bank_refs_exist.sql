-- source: 03 §11 item 10; these tables have no FK to banks
SELECT 'memory_units' AS tbl, x.id::text, x.bank_id FROM memory_units x
WHERE NOT EXISTS (SELECT 1 FROM banks b WHERE b.bank_id = x.bank_id)
UNION ALL
SELECT 'documents', x.id, x.bank_id FROM documents x
WHERE NOT EXISTS (SELECT 1 FROM banks b WHERE b.bank_id = x.bank_id)
UNION ALL
SELECT 'entities', x.id::text, x.bank_id FROM entities x
WHERE NOT EXISTS (SELECT 1 FROM banks b WHERE b.bank_id = x.bank_id)
ORDER BY 1, 2
