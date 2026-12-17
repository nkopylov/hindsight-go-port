-- source: brief level 6; 13 §1.5 item 2. Ids in columns without a schema-local FK must not resolve
-- only in another Hindsight schema. query_to_xml is the read-only way to look into a schema by name.
WITH refs(kind, src, ref, target_table, target_col) AS (
    SELECT 'memory_units.source_memory_ids', u.id::text, s.ref::text, 'memory_units', 'id'
    FROM memory_units u CROSS JOIN LATERAL unnest(u.source_memory_ids) AS s(ref)
    UNION ALL
    SELECT 'invalidated_memory_units.source_memory_ids', u.id::text, s.ref::text, 'memory_units', 'id'
    FROM invalidated_memory_units u CROSS JOIN LATERAL unnest(u.source_memory_ids) AS s(ref)
    UNION ALL
    SELECT 'invalidated_memory_units.entity_ids', u.id::text, s.ref::text, 'entities', 'id'
    FROM invalidated_memory_units u CROSS JOIN LATERAL unnest(u.entity_ids) AS s(ref)
    UNION ALL
    SELECT 'observation_history.observation_id', h.id::text, h.observation_id::text, 'memory_units', 'id'
    FROM observation_history h
    UNION ALL
    SELECT 'graph_maintenance_queue.unit_id', q.bank_id, q.unit_id::text, 'memory_units', 'id'
    FROM graph_maintenance_queue q
    UNION ALL
    SELECT 'entity_maintenance_queue.entity_id', q.bank_id, q.entity_id::text, 'entities', 'id'
    FROM entity_maintenance_queue q
    UNION ALL
    SELECT 'mental_models.entity_id', m.id, m.entity_id::text, 'entities', 'id'
    FROM mental_models m WHERE m.entity_id IS NOT NULL
    UNION ALL
    SELECT 'async_operations.result_metadata.' || k.key, a.operation_id::text, a.result_metadata ->> k.key,
           'async_operations', 'operation_id'
    FROM async_operations a CROSS JOIN (VALUES ('parent_operation_id'), ('superseded_by')) AS k(key)
    WHERE jsonb_typeof(a.result_metadata -> k.key) = 'string'
    UNION ALL
    SELECT 'async_operations.result_metadata.document_id', a.operation_id::text, a.result_metadata ->> 'document_id',
           'documents', 'id'
    FROM async_operations a
    WHERE jsonb_typeof(a.result_metadata -> 'document_id') = 'string'
    UNION ALL
    SELECT 'async_operations.result_metadata.' || k.key, a.operation_id::text, d.ref, 'documents', 'id'
    FROM async_operations a
    CROSS JOIN (VALUES ('document_ids'), ('facts_committed_document_ids')) AS k(key)
    CROSS JOIN LATERAL jsonb_array_elements_text(
        CASE WHEN jsonb_typeof(a.result_metadata -> k.key) = 'array' THEN a.result_metadata -> k.key END) AS d(ref)
), unresolved AS (
    SELECT r.*
    FROM refs r
    WHERE CASE r.target_table
            WHEN 'memory_units' THEN NOT EXISTS (SELECT 1 FROM memory_units x WHERE x.id::text = r.ref)
            WHEN 'entities' THEN NOT EXISTS (SELECT 1 FROM entities x WHERE x.id::text = r.ref)
            WHEN 'async_operations' THEN NOT EXISTS (SELECT 1 FROM async_operations x WHERE x.operation_id::text = r.ref)
            WHEN 'documents' THEN NOT EXISTS (SELECT 1 FROM documents x WHERE x.id = r.ref)
          END
)
SELECT u.kind, u.src, u.ref, n.nspname::text AS found_in
FROM unresolved u
JOIN pg_namespace n ON n.nspname <> current_schema()
                   AND to_regclass(format('%I.%I', n.nspname, u.target_table)) IS NOT NULL
WHERE query_to_xml(format('SELECT 1 AS hit FROM %I.%I WHERE %I::text = %L LIMIT 1',
                          n.nspname, u.target_table, u.target_col, u.ref), false, true, '')::text <> ''
ORDER BY 1, 2, 3, 4
