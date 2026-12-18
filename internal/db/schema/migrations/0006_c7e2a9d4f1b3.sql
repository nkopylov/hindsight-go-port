ALTER TABLE {{.Schema}}.session_turns ADD COLUMN IF NOT EXISTS message_id TEXT;

UPDATE {{.Schema}}.session_turns SET message_id = COALESCE(data->>'id', 'seq:' || seq) WHERE message_id IS NULL;

UPDATE {{.Schema}}.session_turns t SET message_id = t.message_id || ':' || t.seq
FROM (SELECT bank_id, session_id, message_id, min(seq) AS first FROM {{.Schema}}.session_turns
      GROUP BY bank_id, session_id, message_id HAVING count(*) > 1) d
WHERE t.bank_id = d.bank_id AND t.session_id = d.session_id AND t.message_id = d.message_id
  AND t.seq > d.first;

ALTER TABLE {{.Schema}}.session_turns ALTER COLUMN message_id SET NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_session_turns_message ON {{.Schema}}.session_turns (bank_id, session_id, message_id);

ALTER TABLE {{.Schema}}.sessions DROP COLUMN IF EXISTS seen_ids;
