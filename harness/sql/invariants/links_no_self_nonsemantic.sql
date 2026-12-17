-- source: 04 §13 item 4; semantic self-links are links_semantic_self_once
SELECT from_unit_id, link_type, entity_id
FROM memory_links
WHERE from_unit_id = to_unit_id AND link_type <> 'semantic'
ORDER BY 1, 2, 3
