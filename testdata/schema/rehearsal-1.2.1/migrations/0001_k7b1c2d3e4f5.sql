ALTER TABLE {{.Schema}}.banks ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'memory';

CREATE TABLE IF NOT EXISTS {{.Schema}}.kb_documents (
    bank_id TEXT NOT NULL REFERENCES {{.Schema}}.banks(bank_id) ON DELETE CASCADE,
    document_id TEXT NOT NULL,
    filename TEXT,
    content_type TEXT NOT NULL,
    media_type TEXT NOT NULL,
    language TEXT,
    size_bytes BIGINT NOT NULL DEFAULT 0,
    storage_key TEXT,
    content_hash TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    error TEXT,
    passage_count INT NOT NULL DEFAULT 0,
    tags TEXT[] NOT NULL DEFAULT '{}',
    source_document_id TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (bank_id, document_id)
);

CREATE INDEX IF NOT EXISTS idx_kb_documents_tags ON {{.Schema}}.kb_documents USING GIN (tags);

CREATE INDEX IF NOT EXISTS idx_kb_documents_source ON {{.Schema}}.kb_documents (bank_id, source_document_id) WHERE source_document_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_kb_documents_updated ON {{.Schema}}.kb_documents (bank_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS {{.Schema}}.kb_passages (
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
    search_vector tsvector,
    PRIMARY KEY (bank_id, document_id, idx),
    FOREIGN KEY (bank_id, document_id) REFERENCES {{.Schema}}.kb_documents(bank_id, document_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_kb_passages_bank ON {{.Schema}}.kb_passages (bank_id);

CREATE INDEX IF NOT EXISTS idx_kb_passages_search ON {{.Schema}}.kb_passages USING GIN (search_vector);

CREATE TABLE IF NOT EXISTS {{.Schema}}.kb_passage_vectors (
    bank_id TEXT NOT NULL,
    document_id TEXT NOT NULL,
    idx INT NOT NULL,
    role TEXT NOT NULL,
    n INT NOT NULL,
    embedding vector NOT NULL,
    PRIMARY KEY (bank_id, document_id, idx, role, n),
    FOREIGN KEY (bank_id, document_id, idx)
        REFERENCES {{.Schema}}.kb_passages(bank_id, document_id, idx) ON DELETE CASCADE
);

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
