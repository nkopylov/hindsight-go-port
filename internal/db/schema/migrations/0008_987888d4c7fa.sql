ALTER TABLE {{.Schema}}.kb_passages ADD COLUMN IF NOT EXISTS view_of TEXT;

ALTER TABLE {{.Schema}}.kb_staged_passages ADD COLUMN IF NOT EXISTS view_of TEXT;
