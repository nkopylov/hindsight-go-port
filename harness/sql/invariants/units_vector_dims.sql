-- source: 04 §13 item 4; 03 §13; harness.embedding_dims is the profile's dimension
SELECT 'memory_units' AS tbl, id::text, vector_dims(embedding) AS dims
FROM memory_units
WHERE embedding IS NOT NULL AND vector_dims(embedding) <> current_setting('harness.embedding_dims')::int
UNION ALL
SELECT 'mental_models', id, vector_dims(embedding)
FROM mental_models
WHERE embedding IS NOT NULL AND vector_dims(embedding) <> current_setting('harness.embedding_dims')::int
ORDER BY 1, 2
