-- P6.3 synthetic backup source: rows for the tables testdata/seed/p1.dump leaves empty, plus more
-- identity rows, so every table of BACKUP_TABLES and both identity sequences carry data.
-- All values are invented; run on a restore of testdata/seed/p1.dump migrated to the schema head.
BEGIN;
INSERT INTO public.bank_aliases (alias, bank_id, created_at, is_primary) VALUES
  ('p1-docs-alias', 'p1-docs', '2026-02-21 10:00:00+00', true),
  ('p1-other-alias', 'p1-other', '2026-02-21 10:00:01+00', false);
INSERT INTO public.attachments (bank_id, attachment_hash, short_id, media_type, byte_size, storage_key, kind, created_at, document_id, filename) VALUES
  ('p1-docs', repeat('ab', 32), 'att00000001', 'image/png', 4, 'p1-docs/att/1', 'image', '2026-02-21 10:01:00+00', 'trip-notes', 'tile.png'),
  ('p1-docs', repeat('cd', 32), 'att00000002', 'application/pdf', 0, 'p1-docs/att/2', 'file', '2026-02-21 10:01:01+00', 'trip-notes', NULL);
INSERT INTO public.file_storage (storage_key, data) VALUES
  ('p1-docs/att/1', '\x89504e47'::bytea),
  ('p1-docs/att/2', ''::bytea),
  ('p1-docs/att/3', convert_to('Grüße, 日本語 ' || repeat('x', 3000), 'UTF8'));
INSERT INTO public.directives (id, bank_id, name, content, priority, is_active, tags, created_at, updated_at) VALUES
  ('11111111-1111-4111-8111-111111111111', 'p1-docs', 'Be brief', 'Answer in two sentences.', 5, true, ARRAY['style','short']::varchar[], '2026-02-21 10:02:00+00', '2026-02-21 10:02:00+00'),
  ('22222222-2222-4222-8222-222222222222', 'p1-docs', 'Inactive', E'Multi\nline\tcontent with "quotes"', 0, false, NULL, '2026-02-21 10:02:01+00', '2026-02-21 10:02:05.123456+00');
INSERT INTO public.entity_maintenance_queue (bank_id, entity_id, enqueued_at)
  SELECT bank_id, id, '2026-02-21 10:03:00+00' FROM public.entities ORDER BY id LIMIT 2;
INSERT INTO public.graph_maintenance_queue (bank_id, unit_id, enqueued_at, claimed_at)
  SELECT bank_id, id, '2026-02-21 10:04:00+00', CASE WHEN row_number() OVER (ORDER BY id) = 1 THEN NULL ELSE '2026-02-21 10:04:30+00'::timestamptz END
  FROM public.memory_units ORDER BY id LIMIT 3;
INSERT INTO public.invalidated_memory_units (id, bank_id, document_id, text, context, event_date, fact_type, metadata, created_at, updated_at, chunk_id, tags, proof_count, source_memory_ids, observation_scopes, invalidation_reason, invalidated_at, entity_ids, causal_links, attachment_ids) VALUES
  ('33333333-3333-4333-8333-333333333333', 'p1-docs', 'trip-notes', 'Wilhelmina disliked the tram.', 'trip', '2026-02-16 08:00:00+00', 'world', '{"k": [1, 2.5, null], "ü": "x"}', '2026-02-21 10:05:00+00', '2026-02-21 10:05:00+00', NULL, '{a,b}', 3, ARRAY['03b23924-20f5-443e-b3d5-d902b7c60100']::uuid[], '"shared"', 'contradicted', '2026-02-21 10:06:00+00', NULL, '[{"to": 1}]', '{att00000001}'),
  ('44444444-4444-4444-8444-444444444444', 'p1-docs', NULL, 'Undated fact.', NULL, NULL, 'experience', '{}', '2026-02-21 10:05:01+00', '2026-02-21 10:05:01+00', 'c1', '{}', NULL, NULL, NULL, NULL, NULL, '{}', '[]', '{}');
INSERT INTO public.kb_documents (bank_id, document_id, filename, content_type, media_type, size_bytes, storage_key, content_hash, status, error, passage_count, tags, source_document_id, created_at, updated_at, content_tokens) VALUES
  ('p1-docs', 'kb-1', 'manual.pdf', 'application/pdf', 'document', 2048, 'p1-docs/kb/1', 'h1', 'ready', NULL, 2, '{manual}', NULL, '2026-02-21 10:07:00+00', '2026-02-21 10:07:00+00', 512),
  ('p1-docs', 'kb-2', NULL, 'text/plain', 'text', 0, NULL, 'h2', 'failed', 'boom', 0, '{}', 'trip-notes', '2026-02-21 10:07:01+00', '2026-02-21 10:07:02+00', 0);
INSERT INTO public.kb_passages (bank_id, document_id, idx, modality, text, page, start_ms, end_ms, media_key, embedding, search_vector) VALUES
  ('p1-docs', 'kb-1', 0, 'text', 'Turn the knob clockwise.', 1, NULL, NULL, NULL, '[0.1,-0.25,3e-7]', to_tsvector('english', 'Turn the knob clockwise.')),
  ('p1-docs', 'kb-1', 1, 'audio', NULL, NULL, 1000, 2500, 'p1-docs/kb/1/a', '[1,0,0]', NULL);
INSERT INTO public.kb_passage_vectors (bank_id, document_id, idx, role, n, embedding) VALUES
  ('p1-docs', 'kb-1', 0, 'summary', 0, '[0.5,0.5]'),
  ('p1-docs', 'kb-1', 1, 'chunk', 2, '[-1,2,-3,4]');
INSERT INTO public.kb_staged_passages (bank_id, document_id, idx, modality, text, page, start_ms, end_ms, media_key, embedding) VALUES
  ('p1-docs', 'kb-2', 0, 'text', 'Staged.', NULL, NULL, NULL, NULL, '[0.125]');
INSERT INTO public.kb_staged_passage_vectors (bank_id, document_id, idx, role, n, embedding) VALUES
  ('p1-docs', 'kb-2', 0, 'chunk', 0, '[0.25,0.75]');
INSERT INTO public.knowledge_pages (id, bank_id, parent_id, kind, name, mental_model_id, sort_order, managed, created_at, updated_at) VALUES
  ('folder-1', 'p1-docs', NULL, 'folder', 'Travel', NULL, 0, false, '2026-02-21 10:08:00+00', '2026-02-21 10:08:00+00'),
  ('page-1', 'p1-docs', 'folder-1', 'page', 'Lisbon trip', 'mm-trip', 1, true, '2026-02-21 10:08:01+00', '2026-02-21 10:08:01+00');
INSERT INTO public.webhooks (id, bank_id, url, secret, event_types, enabled, created_at, updated_at, http_config) VALUES
  ('55555555-5555-4555-8555-555555555555', 'p1-docs', 'http://127.0.0.1:9/hook', 's3cret', '{retain.completed,consolidation.completed}', true, '2026-02-21 10:09:00+00', '2026-02-21 10:09:00+00', '{"timeout": 5}'),
  ('66666666-6666-4666-8666-666666666666', NULL, 'http://127.0.0.1:9/global', NULL, '{}', false, '2026-02-21 10:09:01+00', '2026-02-21 10:09:01+00', '{}');
INSERT INTO public.observation_history (observation_id, bank_id, content, changed_at)
  SELECT id, bank_id, jsonb_build_object('text', text, 'n', 1), '2026-02-21 10:10:00+00' FROM public.memory_units ORDER BY id LIMIT 3;
INSERT INTO public.mental_model_history (mental_model_id, bank_id, content, changed_at) VALUES
  ('mm-kitchen', 'p1-docs', '{"content": "v1"}', '2026-02-21 10:11:00+00'),
  ('mm-manual', 'p1-docs', '{"content": "v1", "x": [true, false]}', '2026-02-21 10:11:01+00');
INSERT INTO public.sessions (bank_id, session_id, document_id, settings, metadata, message_count, last_seq, last_turn_end, created_at, updated_at) VALUES
  ('p1-docs', 'sess-1', 'session:sess-1', '{"mode": "watch"}', '{"ü": [1, null]}', 2, 2, 'assistant', '2026-02-21 10:12:00+00', '2026-02-21 10:12:05+00');
INSERT INTO public.session_turns (bank_id, session_id, seq, role, created_at, text, data, search_vector, message_id) VALUES
  ('p1-docs', 'sess-1', 1, 'user', '2026-02-21 10:12:01+00', 'Where is the tram stop?', '{"id": "m1"}', to_tsvector('english', 'Where is the tram stop?'), 'm1'),
  ('p1-docs', 'sess-1', 2, 'assistant', '2026-02-21 10:12:02+00', NULL, '{}', NULL, 'seq:2');
INSERT INTO public.session_moments (bank_id, session_id, seq, at, thought_seq, thought_number, record, thought) VALUES
  ('p1-docs', 'sess-1', 1, '2026-02-21 10:12:03+00', 1, 1, '{"kind": "turn"}', '{"text": "noted"}'),
  ('p1-docs', 'sess-1', 2, '2026-02-21 10:12:04+00', NULL, NULL, '{"kind": "save"}', NULL);
COMMIT;
