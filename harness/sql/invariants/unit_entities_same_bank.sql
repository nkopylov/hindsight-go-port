-- source: 04 §13 item 4
SELECT ue.unit_id, ue.entity_id
FROM unit_entities ue
JOIN memory_units u ON u.id = ue.unit_id
JOIN entities e ON e.id = ue.entity_id
WHERE u.bank_id <> e.bank_id
ORDER BY 1, 2
