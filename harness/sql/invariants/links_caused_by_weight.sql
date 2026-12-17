-- source: 04 §8.4, §13 item 4
SELECT from_unit_id, to_unit_id, weight
FROM memory_links
WHERE link_type = 'caused_by' AND weight <> 1.0
ORDER BY 1, 2
