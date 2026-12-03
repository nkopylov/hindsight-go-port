BEGIN READ ONLY;
SELECT l.link_type, m.fact_type, (l.from_unit_id=l.to_unit_id) self, count(*), min(l.weight), max(l.weight), min(l.created_at), max(l.created_at)
FROM memory_links l JOIN memory_units m ON m.id=l.from_unit_id GROUP BY 1,2,3 ORDER BY 1,2,3;
SELECT count(*) FILTER (WHERE fact_type='observation' AND cardinality(source_memory_ids)=0) obs_without_sources FROM memory_units;
SELECT DISTINCT unnest(tags) tag_prefix_sample FROM (SELECT tags FROM memory_units) t LIMIT 0;
SELECT split_part(t,':',1) tag_kind, count(*) FROM memory_units, unnest(tags) t GROUP BY 1 ORDER BY 2 DESC;
SELECT operation_type, status, worker_id IS NOT NULL owned, count(*) FROM async_operations GROUP BY 1,2,3 ORDER BY 1,2,3;
SELECT count(*) entity_names_dup FROM (SELECT bank_id, lower(canonical_name) FROM entities GROUP BY 1,2 HAVING count(*)>1) x;
ROLLBACK;
