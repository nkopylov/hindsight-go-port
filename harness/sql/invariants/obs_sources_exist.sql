-- source: 06 §4.3; 17 §3.7
SELECT o.id, s.id AS source_id
FROM memory_units o
CROSS JOIN LATERAL unnest(o.source_memory_ids) AS s(id)
LEFT JOIN memory_units f ON f.id = s.id
WHERE o.fact_type = 'observation'
  AND (f.id IS NULL OR f.bank_id <> o.bank_id OR f.fact_type NOT IN ('experience', 'world'))
ORDER BY 1, 2
