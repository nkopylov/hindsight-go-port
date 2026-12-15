-- source: 17 F4, FC-1, H-20; plan phase 6 P6.9. On production the exact rule (links_semantic_self_once) is only reported.
SELECT from_unit_id, count(*) AS self_links
FROM memory_links
WHERE from_unit_id = to_unit_id AND link_type = 'semantic'
GROUP BY from_unit_id
HAVING count(*) > 1
ORDER BY 1
