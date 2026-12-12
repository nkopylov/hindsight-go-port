-- source: 12 §3.1-3.2; plan P5.22: a page has a model of its own bank, a folder has none, a parent is a folder of the bank
SELECT p.bank_id, p.id, p.kind, p.parent_id, p.mental_model_id
FROM knowledge_pages p
LEFT JOIN mental_models m ON m.bank_id = p.bank_id AND m.id = p.mental_model_id
LEFT JOIN knowledge_pages f ON f.bank_id = p.bank_id AND f.id = p.parent_id AND f.kind = 'folder'
WHERE (p.kind = 'page') <> (m.id IS NOT NULL)
   OR (p.kind = 'folder' AND p.mental_model_id IS NOT NULL)
   OR (p.parent_id IS NOT NULL AND f.id IS NULL)
ORDER BY 1, 2
