-- Two memory banks with rows in every bank-scoped table, one of them in a knowledge bank, plus an
-- empty bank. :s is the schema.
SET search_path = :"s", public;
INSERT INTO banks (bank_id, name, kind) VALUES ('alpha', 'Alpha', 'memory'), ('it''s/b', NULL, 'memory'), ('empty', NULL, 'memory');
INSERT INTO bank_aliases (alias, bank_id) VALUES ('first', 'alpha'), ('second', 'alpha'), ('other', 'it''s/b');
INSERT INTO documents (id, bank_id, original_text) SELECT 'doc', b, 'see ⟦hs-att:aaaaaaaaaaaa⟧' FROM unnest(ARRAY['alpha', 'it''s/b']) b;
INSERT INTO documents (id, bank_id, original_text) VALUES ('untold', 'alpha', NULL);
INSERT INTO chunks (chunk_id, document_id, bank_id, chunk_index, chunk_text)
  SELECT b || '_doc_0', 'doc', b, 0, 'chunk' FROM unnest(ARRAY['alpha', 'it''s/b']) b;
INSERT INTO memory_units (id, bank_id, document_id, chunk_id, text, fact_type, event_date, occurred_start, occurred_end, mentioned_at, consolidated_at, embedding)
  SELECT md5(b || i)::uuid, b, 'doc', b || '_doc_0', 'Факт ' || i || ' of ' || b, (ARRAY['world', 'experience', 'observation'])[1 + i % 3], now(),
    CASE WHEN i % 4 > 0 THEN timestamptz '2024-01-31 23:30:00+00' + i * interval '9 days' END,
    CASE WHEN i % 4 = 2 THEN timestamptz '2025-03-01 00:00:00+00' END,
    CASE WHEN i % 5 > 0 THEN timestamptz '2025-06-30 22:00:00+00' END, now(),
    CASE WHEN i % 10 > 0 THEN array_fill((i / 100.0)::real, ARRAY[384])::vector END
  FROM unnest(ARRAY['alpha', 'it''s/b']) b, generate_series(1, 40) i;
UPDATE memory_units SET source_memory_ids = ARRAY[md5(bank_id || '1')::uuid] WHERE fact_type = 'observation';
-- Observations that cite a memory that is gone: alone, and next to one that is not.
UPDATE memory_units SET source_memory_ids = ARRAY[md5('gone')::uuid] WHERE id = md5('alpha2')::uuid;
UPDATE memory_units SET source_memory_ids = ARRAY[md5('gone')::uuid, md5('alpha3')::uuid] WHERE id = md5('alpha5')::uuid;
INSERT INTO entities (id, bank_id, canonical_name)
  SELECT md5(b || n)::uuid, b, n FROM unnest(ARRAY['alpha', 'it''s/b']) b, unnest(ARRAY['Zoë', 'alice', 'Bob', 'Émile', 'Анна']) n;
INSERT INTO unit_entities (unit_id, entity_id)
  SELECT m.id, e.id FROM memory_units m JOIN entities e USING (bank_id) WHERE m.fact_type <> 'experience';
INSERT INTO entity_cooccurrences (entity_id_1, entity_id_2)
  SELECT a.id, b.id FROM entities a JOIN entities b ON a.bank_id = b.bank_id AND a.id < b.id;
INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, bank_id)
  SELECT md5(b || '1')::uuid, md5(b || '3')::uuid, 'semantic', b FROM unnest(ARRAY['alpha', 'it''s/b']) b;
INSERT INTO invalidated_memory_units (id, bank_id, document_id, text) VALUES (md5('inv')::uuid, 'alpha', 'doc', 'old');
INSERT INTO observation_history (observation_id, bank_id, content) VALUES (md5('alpha8')::uuid, 'alpha', '{"a": 1}');
INSERT INTO mental_models (id, bank_id, subtype, name, source_query, content, embedding)
  SELECT 'mm', b, 'pinned', 'Model of ' || b, 'q?', 'it is ' || b, array_fill(0.3::real, ARRAY[384])::vector FROM unnest(ARRAY['alpha', 'it''s/b']) b;
INSERT INTO mental_model_history (mental_model_id, bank_id, content) VALUES ('mm', 'alpha', '{}');
INSERT INTO knowledge_pages (id, bank_id, kind, name, mental_model_id) VALUES ('folder', 'alpha', 'folder', 'F', NULL), ('page', 'alpha', 'page', 'P', 'mm');
INSERT INTO directives (id, bank_id, name, content) VALUES (md5('dir')::uuid, 'alpha', 'tone', 'be brief');
INSERT INTO webhooks (id, bank_id, url) VALUES (md5('wh')::uuid, 'alpha', 'http://127.0.0.1:1/');
INSERT INTO async_operations (operation_id, bank_id, operation_type, status) VALUES (md5('op')::uuid, 'alpha', 'retain', 'completed');
INSERT INTO audit_log (action, transport, bank_id) VALUES ('retain', 'http', 'alpha');
INSERT INTO llm_requests (status, bank_id) VALUES ('ok', 'alpha');
INSERT INTO bank_stats_cache (bank_id, payload) VALUES ('alpha', '{}');
INSERT INTO entity_maintenance_queue (bank_id, entity_id) VALUES ('alpha', md5('alphaBob')::uuid);
INSERT INTO graph_maintenance_queue (bank_id, unit_id) VALUES ('alpha', md5('alpha1')::uuid);
INSERT INTO sessions (bank_id, session_id, document_id) VALUES ('alpha', 's', 'doc');
INSERT INTO session_turns (bank_id, session_id, seq, role, message_id) VALUES ('alpha', 's', 1, 'user', 'm1');
INSERT INTO session_moments (bank_id, session_id, seq, record) VALUES ('alpha', 's', 1, '{}');
-- Stored files: small, in chunks, before the tenant layout, a converted original without bytes, an archive no row names.
SELECT 'tenants/' || :'s' || '/banks/alpha/' AS p \gset
INSERT INTO file_storage (storage_key, data) VALUES
  (:'p' || 'attachments/a', 'small'), (:'p' || 'attachments/b', E'HINDSIGHT_STORAGE_CHUNK_MANIFEST_V1\n{"chunks":2,"total_bytes":6,"chunk_size":4194304}'),
  (:'p' || 'attachments/b#chunk=000000', 'one'), (:'p' || 'attachments/b#chunk=000001', 'two'),
  (:'p' || 'exports/x.zip', 'archive'), ('legacy/c', 'legacy'), (:'p' || 'attachments/d', 'untold');
INSERT INTO attachments (bank_id, document_id, attachment_hash, short_id, media_type, byte_size, storage_key, created_at) VALUES
  ('alpha', 'doc', 'h1', 'aaaaaaaaaaaa', 'image/png', 5, :'p' || 'attachments/a', now() - interval '30 days'),
  ('alpha', 'doc', 'h2', 'bbbbbbbbbbbb', 'image/png', 6, :'p' || 'attachments/b', now() - interval '30 days'),
  ('alpha', 'failed', 'h3', 'cccccccccccc', 'image/png', 6, 'legacy/c', now() - interval '30 days'),
  ('alpha', 'untold', 'h4', 'dddddddddddd', 'image/png', 6, :'p' || 'attachments/d', now() - interval '30 days');
UPDATE documents SET file_storage_key = :'p' || 'files/converted.pdf', file_original_name = 'c.pdf' WHERE id = 'doc' AND bank_id = 'alpha';
