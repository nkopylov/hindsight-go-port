-- source: 06 §4.3
SELECT id, cardinality(source_memory_ids) AS sources
FROM memory_units
WHERE fact_type = 'observation'
  AND cardinality(source_memory_ids) <> (SELECT count(DISTINCT e) FROM unnest(source_memory_ids) AS e)
ORDER BY id
