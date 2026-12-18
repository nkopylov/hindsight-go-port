CREATE TABLE IF NOT EXISTS {{.Schema}}.session_turns (
    bank_id       TEXT NOT NULL,
    session_id    TEXT NOT NULL,
    seq           BIGINT NOT NULL,
    role          TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    text          TEXT,
    data          JSONB NOT NULL DEFAULT '{}'::jsonb,
    search_vector tsvector,
    PRIMARY KEY (bank_id, session_id, seq),
    FOREIGN KEY (bank_id) REFERENCES {{.Schema}}.banks(bank_id) ON DELETE CASCADE
);

-- create_session_turns_native_index: btree_gin is required at bootstrap (DV-27 b), so its fallback index is never taken.
CREATE INDEX IF NOT EXISTS idx_session_turns_text_search ON {{.Schema}}.session_turns USING GIN (bank_id, search_vector) WITH (fastupdate = off);

CREATE INDEX IF NOT EXISTS idx_session_turns_created ON {{.Schema}}.session_turns (created_at);

CREATE TABLE IF NOT EXISTS {{.Schema}}.session_moments (
    bank_id     TEXT NOT NULL,
    session_id  TEXT NOT NULL,
    seq         BIGINT NOT NULL,
    at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    thought_seq    INTEGER,
    thought_number INTEGER,
    record      JSONB NOT NULL,
    thought     JSONB,
    PRIMARY KEY (bank_id, session_id, seq),
    FOREIGN KEY (bank_id) REFERENCES {{.Schema}}.banks(bank_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_session_moments_at ON {{.Schema}}.session_moments (at);

CREATE INDEX IF NOT EXISTS idx_session_moments_thought_number ON {{.Schema}}.session_moments (bank_id, thought_number) WHERE thought_number IS NOT NULL;
