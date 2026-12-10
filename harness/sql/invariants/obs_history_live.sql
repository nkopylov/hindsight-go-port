-- source: 06 §4.3; plan phase 4 G4.6
-- phase: after-quiescence
SELECT h.id, h.bank_id, h.observation_id
FROM observation_history h
WHERE NOT EXISTS (SELECT 1 FROM memory_units m
                  WHERE m.id = h.observation_id AND m.bank_id = h.bank_id AND m.fact_type = 'observation')
ORDER BY h.id
