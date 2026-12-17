-- source: 04 §8.2, §13 item 4
SELECT from_unit_id, to_unit_id, weight
FROM memory_links
WHERE link_type = 'temporal' AND NOT (weight BETWEEN 0.3 AND 1.0)
ORDER BY 1, 2
