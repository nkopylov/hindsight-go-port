-- source: 06 §4.3; plan phase 4 G4.6 (candidate)
-- phase: after-quiescence
-- severity: verify-first
SELECT o.id, f.id AS source_id
FROM memory_units o
JOIN memory_units f ON f.id = ANY(o.source_memory_ids)
WHERE o.fact_type = 'observation'
  AND f.consolidated_at IS NULL
ORDER BY 1, 2
