-- source: 04 §8.3, §13 item 4 (semantic_link_min_similarity = 0.7)
SELECT from_unit_id, to_unit_id, weight
FROM memory_links
WHERE link_type = 'semantic' AND NOT (weight BETWEEN 0.7 AND 1.0)
ORDER BY 1, 2
