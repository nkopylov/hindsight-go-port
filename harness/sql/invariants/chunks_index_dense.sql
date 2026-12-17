-- source: 04 §13 item 4
SELECT bank_id, document_id, count(*) AS chunks, min(chunk_index) AS lo, max(chunk_index) AS hi
FROM chunks
GROUP BY bank_id, document_id
HAVING min(chunk_index) <> 0 OR max(chunk_index) <> count(*) - 1 OR count(DISTINCT chunk_index) <> count(*)
ORDER BY 1, 2
