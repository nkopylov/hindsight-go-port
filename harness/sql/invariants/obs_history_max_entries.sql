-- source: 06 §4.3 (observation_history_max_entries, default 50); plan phase 4 G4.6
-- phase: after-quiescence
SELECT bank_id, observation_id, count(*) AS entries
FROM observation_history
GROUP BY bank_id, observation_id
HAVING count(*) > 50
ORDER BY 1, 2
