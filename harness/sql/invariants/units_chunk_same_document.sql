-- source: 04 §13 item 4
SELECT u.id, u.chunk_id
FROM memory_units u
WHERE u.chunk_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM chunks c
                  WHERE c.chunk_id = u.chunk_id AND c.bank_id = u.bank_id
                    AND c.document_id IS NOT DISTINCT FROM u.document_id)
ORDER BY u.id
