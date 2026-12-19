-- source: 04 §8.3, 17 F4, FC-1, H-20 (rule as the 1.3.0 code writes it, D12)
-- Only the streaming retain's final ANN pass writes a semantic self-link (seed = committed unit,
-- top_k 20, no from <> to filter); the delta path (ANN before insert, within-batch diagonal -inf) and
-- graph maintenance (strips self-links) never do. So: at most one per unit, none for observations or
-- units without an embedding, and an embedded world/experience unit may lack it only if
--   (a) its chunk was stored after another surviving chunk of its document (delta re-extraction;
--       needs the clock to move between the retains, as it does in the corpus and on prod), or
--   (b) 20 or more other units of its bank and fact_type share its embedding (the LIMIT 20 tie can
--       leave out the seed's own row), or
--   (c) its chunk is its document's last and was stored after the document (1.3.3 d8d03e044: an append
--       re-cuts only the last chunk, through the delta path).
SELECT u.id, u.fact_type, count(l.from_unit_id) AS self_links
FROM memory_units u
LEFT JOIN memory_links l ON l.from_unit_id = u.id AND l.to_unit_id = u.id AND l.link_type = 'semantic'
GROUP BY u.id
HAVING count(l.from_unit_id) > CASE WHEN u.fact_type = 'observation' OR u.embedding IS NULL THEN 0 ELSE 1 END
    OR (count(l.from_unit_id) = 0 AND u.fact_type <> 'observation' AND u.embedding IS NOT NULL
        AND NOT EXISTS (
            SELECT 1
            FROM chunks c
            JOIN chunks o ON o.bank_id = c.bank_id AND o.document_id = c.document_id AND o.created_at < c.created_at
            WHERE c.chunk_id = u.chunk_id)
        AND NOT EXISTS (
            SELECT 1
            FROM chunks c
            JOIN documents doc ON doc.bank_id = c.bank_id AND doc.id = c.document_id AND doc.created_at < c.created_at
            WHERE c.chunk_id = u.chunk_id
              AND NOT EXISTS (SELECT 1 FROM chunks n
                              WHERE n.bank_id = c.bank_id AND n.document_id = c.document_id
                                AND n.chunk_index > c.chunk_index))
        AND (SELECT count(*)
             FROM memory_units d
             WHERE d.bank_id = u.bank_id AND d.fact_type = u.fact_type AND d.id <> u.id
               AND d.embedding = u.embedding) < 20)
ORDER BY u.id
