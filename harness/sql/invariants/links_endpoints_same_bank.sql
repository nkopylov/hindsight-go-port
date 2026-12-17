-- source: 04 §13 item 4; 03 §13
SELECT l.from_unit_id, l.to_unit_id, l.link_type, l.entity_id, l.bank_id
FROM memory_links l
LEFT JOIN memory_units f ON f.id = l.from_unit_id
LEFT JOIN memory_units t ON t.id = l.to_unit_id
LEFT JOIN entities e ON e.id = l.entity_id
WHERE f.id IS NULL OR t.id IS NULL
   OR f.bank_id <> l.bank_id OR t.bank_id <> l.bank_id
   OR (l.entity_id IS NOT NULL AND (e.id IS NULL OR e.bank_id <> l.bank_id))
ORDER BY 1, 2, 3, 4
