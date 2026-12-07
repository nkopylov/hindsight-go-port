-- source: 06 §4.3; 17 §3.7
SELECT id, proof_count
FROM memory_units
WHERE fact_type = 'observation'
  AND proof_count IS DISTINCT FROM (SELECT count(DISTINCT e) FROM unnest(source_memory_ids) AS e)
ORDER BY id
