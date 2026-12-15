UPDATE {{.Schema}}.kb_passages SET search_vector = to_tsvector('simple', coalesce(text, ''));

ALTER TABLE {{.Schema}}.kb_documents DROP COLUMN IF EXISTS language;
