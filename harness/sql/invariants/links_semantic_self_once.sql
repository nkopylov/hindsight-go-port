-- source: 17 F4, 04 §8.3, FC-1, 18 §P0.14: a semantic self-link appears at most once (unique index), and
-- never on observations or units without an embedding; delta-path units have none, so "exactly one" is not checked here
SELECT u.id, u.fact_type, count(l.from_unit_id) AS self_links
FROM memory_units u
LEFT JOIN memory_links l ON l.from_unit_id = u.id AND l.to_unit_id = u.id AND l.link_type = 'semantic'
GROUP BY u.id
HAVING count(l.from_unit_id) > CASE WHEN u.fact_type = 'observation' OR u.embedding IS NULL THEN 0 ELSE 1 END
ORDER BY u.id
