-- source: 12 §2.2 (the pinned insert writes a single space); plan P5.22
SELECT bank_id, id, description
FROM mental_models
WHERE subtype = 'pinned' AND description IS DISTINCT FROM ' '
ORDER BY 1, 2
