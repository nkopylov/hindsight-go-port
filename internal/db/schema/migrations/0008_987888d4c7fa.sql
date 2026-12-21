CREATE TABLE IF NOT EXISTS {{.Schema}}.kb_staged_passages (
    bank_id TEXT NOT NULL,
    document_id TEXT NOT NULL,
    idx INT NOT NULL,
    modality TEXT NOT NULL,
    text TEXT,
    page INT,
    start_ms INT,
    end_ms INT,
    media_key TEXT,
    embedding vector NOT NULL,
    PRIMARY KEY (bank_id, document_id, idx),
    FOREIGN KEY (bank_id, document_id) REFERENCES {{.Schema}}.kb_documents(bank_id, document_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS {{.Schema}}.kb_staged_passage_vectors (
    bank_id TEXT NOT NULL,
    document_id TEXT NOT NULL,
    idx INT NOT NULL,
    role TEXT NOT NULL,
    n INT NOT NULL,
    embedding vector NOT NULL,
    PRIMARY KEY (bank_id, document_id, idx, role, n),
    FOREIGN KEY (bank_id, document_id, idx)
        REFERENCES {{.Schema}}.kb_staged_passages(bank_id, document_id, idx) ON DELETE CASCADE
);

ALTER TABLE {{.Schema}}.kb_passages ADD COLUMN IF NOT EXISTS view_of TEXT;

ALTER TABLE {{.Schema}}.kb_staged_passages ADD COLUMN IF NOT EXISTS view_of TEXT;
