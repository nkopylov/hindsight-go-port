-- source: 12 §3.4 (KEEP_PARENT, cycle check); plan P5.22
WITH RECURSIVE up AS (
    SELECT bank_id, id AS node, parent_id, ARRAY[id::text] AS path FROM knowledge_pages
    UNION ALL
    SELECT up.bank_id, up.node, p.parent_id, up.path || p.id::text
    FROM up JOIN knowledge_pages p ON p.bank_id = up.bank_id AND p.id = up.parent_id
    WHERE p.id::text <> ALL(up.path)
)
SELECT DISTINCT bank_id, node FROM up WHERE parent_id::text = ANY(path) ORDER BY 1, 2
