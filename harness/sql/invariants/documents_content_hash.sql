-- source: 04 §13 item 4; _sanitize_text drops C0 controls except tab, LF, CR, and DEL (text holds no NUL or surrogates)
-- severity: verify-first
SELECT bank_id, id, content_hash
FROM documents
WHERE original_text IS NOT NULL
  AND content_hash IS DISTINCT FROM encode(sha256(convert_to(
        regexp_replace(original_text, '[\x01-\x08\x0b\x0c\x0e-\x1f\x7f]', '', 'g'), 'UTF8')), 'hex')
ORDER BY 1, 2
