ALTER TABLE {{.Schema}}.kb_documents ADD COLUMN IF NOT EXISTS content_tokens BIGINT NOT NULL DEFAULT 0;
