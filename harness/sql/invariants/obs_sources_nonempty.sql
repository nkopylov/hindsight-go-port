-- source: 06 §4.3, §11 item 3; plan phase 4 G4.6
SELECT id, bank_id
FROM memory_units
WHERE fact_type = 'observation'
  AND coalesce(cardinality(source_memory_ids), 0) = 0
ORDER BY id
