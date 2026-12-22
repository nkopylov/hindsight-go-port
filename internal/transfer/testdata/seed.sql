INSERT INTO banks (bank_id, name, disposition, mission, config, created_at) VALUES
  ('src', 'src', '{"skepticism": 4, "literalism": 2, "empathy": 3}', 'Keep the café''s books', '{"retain_mission": "x", "reflect_mission": "ü 日本", "observations_mission": null}', '2026-01-01'),
  ('bystander', NULL, '{"skepticism": 3, "literalism": 3, "empathy": 3}', '', '{}', '2026-01-01');
INSERT INTO documents (id, bank_id, original_text, content_hash, created_at, updated_at, retain_params, tags) VALUES
  ('doc-1', 'src', 'Anna runs the café. It opened in 2019.', 'h1', '2026-02-01 10:00:00.123456+00', '2026-02-01', '{"context": "chat", "event_date": "2026-01-31T00:00:00+00:00", "n": 1.50}', '{team,"a b"}'),
  ('doc_2/ü', 'src', NULL, 'h2', '2026-02-02', '2026-02-02', NULL, '{}'),
  ('bare', 'src', '', NULL, '2026-02-03', '2026-02-03', '{}', '{}');
INSERT INTO documents (id, bank_id, original_text, created_at) SELECT 'bulk-' || i, 'src', 'note ' || i, '2026-03-01'::timestamptz + i * interval '1 minute' FROM generate_series(1, 120) i;
INSERT INTO chunks (chunk_id, document_id, bank_id, chunk_index, chunk_text, content_hash) VALUES
  ('src_doc-1_0', 'doc-1', 'src', 0, 'Anna runs the café.', 'c0'), ('src_doc-1_1', 'doc-1', 'src', 1, 'It opened in 2019.', 'c1'),
  ('src_doc%5F2%2Fü_0', 'doc_2/ü', 'src', 0, 'Bruno bakes <bread> & "rolls".', 'c2');
INSERT INTO memory_units (id, bank_id, document_id, text, fact_type, context, event_date, occurred_start, occurred_end, mentioned_at, metadata, created_at,
    chunk_id, tags, observation_scopes, consolidated_at, consolidation_failed_at, proof_count, source_memory_ids) VALUES
  ('5eed0000-0000-4000-8000-000000000001', 'src', 'doc-1', 'Anna runs the café', 'world', 'chat', '2026-01-31', '2026-01-31 08:00+02', '2026-01-31 09:30', '2026-01-31', '{"k": "v", "n": 1.50, "b": true, "z": null}', '2026-02-01 10:00:01', 'src_doc-1_0', '{team}', '"combined"', '2026-02-05', NULL, 1, NULL),
  ('5eed0000-0000-4000-8000-000000000002', 'src', 'doc-1', 'The café opened in 2019', 'world', NULL, '2019-01-01', '2019-01-01', NULL, NULL, '{}', '2026-02-01 10:00:02', 'src_doc-1_1', '{}', '[["team"], ["a b", "team"]]', NULL, '2026-02-06', 1, NULL),
  ('5eed0000-0000-4000-8000-000000000003', 'src', 'doc-1', 'I congratulated Anna', 'experience', '', '2026-01-30', NULL, NULL, NULL, '{}', '2026-02-01 10:00:03', NULL, '{}', NULL, NULL, NULL, 1, NULL),
  ('5eed0000-0000-4000-8000-000000000004', 'src', 'doc_2/ü', 'Bruno bakes <bread> & "rolls"', 'world', 'x', 'infinity', NULL, NULL, '2026-02-02', '{}', '2026-02-02', 'src_doc%5F2%2Fü_0', '{}', NULL, '2026-02-05', NULL, 1, NULL),
  ('5eed0000-0000-4000-8000-000000000005', 'src', 'doc_2/ü', 'Anna runs the café early', 'world', 'x', '0001-01-01', NULL, NULL, NULL, '{}', '2026-02-02', NULL, '{}', NULL, NULL, NULL, 1, NULL),
  ('5eed0000-0000-4000-8000-000000000011', 'src', NULL, 'Anna and Bruno run a bakery café', 'observation', NULL, '2026-02-05', '2026-01-31', '2026-02-02', '2026-02-02', '{}', '2026-02-05', NULL, '{team}', '"per_tag"', NULL, NULL, 2, '{5eed0000-0000-4000-8000-000000000001,5eed0000-0000-4000-8000-000000000004}'),
  ('5eed0000-0000-4000-8000-000000000012', 'src', NULL, 'The café has a past', 'observation', NULL, '2026-02-05', NULL, NULL, NULL, '{}', '2026-02-06', NULL, '{}', NULL, NULL, NULL, 0, '{5eed0000-0000-4000-8000-000000000002}'),
  ('5eed0000-0000-4000-8000-000000000013', 'src', NULL, 'Half its sources are gone', 'observation', NULL, '2026-02-05', NULL, NULL, NULL, '{}', '2026-02-07', NULL, '{}', NULL, NULL, NULL, 2, '{5eed0000-0000-4000-8000-000000000001,5eed0000-0000-4000-8000-0000000000ff}');
INSERT INTO memory_units (bank_id, document_id, text, fact_type, event_date, mentioned_at, created_at)
  SELECT 'src', 'bulk-' || i, md5('a' || i) || ' ' || md5('b' || i), 'world', '2026-03-01'::timestamptz + i * i * interval '1 minute', '2026-03-01'::timestamptz + i * i * interval '1 minute', '2026-03-01'::timestamptz + i * interval '1 minute' FROM generate_series(1, 120) i;
INSERT INTO entities (id, bank_id, canonical_name, first_seen, last_seen, mention_count) VALUES
  ('5eed0000-0000-4000-8000-0000000000a1', 'src', 'Anna', '2026-01-01', '2026-02-01', 2), ('5eed0000-0000-4000-8000-0000000000a2', 'src', 'Bruno', '2026-01-01', '2026-02-01', 2),
  ('5eed0000-0000-4000-8000-0000000000a3', 'src', 'café', '2026-01-01', '2026-02-01', 2), ('5eed0000-0000-4000-8000-0000000000a4', 'src', 'unused', '2026-01-01', '2026-02-01', 2);
INSERT INTO unit_entities (unit_id, entity_id) VALUES
  ('5eed0000-0000-4000-8000-000000000001', '5eed0000-0000-4000-8000-0000000000a1'), ('5eed0000-0000-4000-8000-000000000001', '5eed0000-0000-4000-8000-0000000000a3'),
  ('5eed0000-0000-4000-8000-000000000002', '5eed0000-0000-4000-8000-0000000000a3'), ('5eed0000-0000-4000-8000-000000000003', '5eed0000-0000-4000-8000-0000000000a1'),
  ('5eed0000-0000-4000-8000-000000000004', '5eed0000-0000-4000-8000-0000000000a2'), ('5eed0000-0000-4000-8000-000000000005', '5eed0000-0000-4000-8000-0000000000a2'),
  ('5eed0000-0000-4000-8000-000000000005', '5eed0000-0000-4000-8000-0000000000a1');
INSERT INTO memory_links (bank_id, from_unit_id, to_unit_id, link_type, weight) VALUES
  ('src', '5eed0000-0000-4000-8000-000000000003', '5eed0000-0000-4000-8000-000000000001', 'caused_by', 1),
  ('src', '5eed0000-0000-4000-8000-000000000001', '5eed0000-0000-4000-8000-000000000003', 'enables', 1),
  ('src', '5eed0000-0000-4000-8000-000000000005', '5eed0000-0000-4000-8000-000000000001', 'caused_by', 1);
INSERT INTO async_operations (operation_id, bank_id, operation_type, status, created_at, updated_at, completed_at, result_metadata, task_payload, error_message)
  SELECT ('5eed0000-0000-4000-8001-' || lpad(i::text, 12, '0'))::uuid, 'src', 'retain', CASE i % 5 WHEN 0 THEN 'pending' WHEN 1 THEN 'failed' ELSE 'completed' END,
    '2026-02-01', '2026-02-01', '2026-02-01', jsonb_build_object('items_count', i, 'ratio', 0.10), '{"type": "batch_retain"}', CASE i % 5 WHEN 1 THEN 'boom' END FROM generate_series(1, 130) i;
INSERT INTO graph_maintenance_queue (bank_id, unit_id, enqueued_at, claimed_at) VALUES
  ('src', '5eed0000-0000-4000-8000-000000000001', '2026-02-07', '2026-02-08'), ('src', '5eed0000-0000-4000-8000-0000000000ff', '2026-02-07', NULL);
INSERT INTO entity_maintenance_queue (bank_id, entity_id, enqueued_at) VALUES
  ('src', '5eed0000-0000-4000-8000-0000000000a1', '2026-02-07'), ('src', '5eed0000-0000-4000-8000-0000000000a4', '2026-02-07'), ('src', '5eed0000-0000-4000-8000-0000000000ee', '2026-02-07');
INSERT INTO invalidated_memory_units (id, bank_id, document_id, text, fact_type, metadata, created_at, updated_at, chunk_id, tags, entity_ids, causal_links, invalidation_reason, invalidated_at, observation_scopes) VALUES
  ('5eed0000-0000-4000-8000-000000000021', 'src', 'doc-1', 'Anna sold the café', 'world', '{"n": 2.0}', '2026-02-01', '2026-02-01', 'src_doc-1_1', '{team}',
   '{5eed0000-0000-4000-8000-0000000000a3,5eed0000-0000-4000-8000-0000000000a1,5eed0000-0000-4000-8000-0000000000ee}',
   '[{"from_unit_id": "5eed0000-0000-4000-8000-000000000001", "to_unit_id": "5eed0000-0000-4000-8000-000000000003", "link_type": "enables", "weight": 1.0},
     {"from_unit_id": "5eed0000-0000-4000-8000-000000000001", "to_unit_id": "5eed0000-0000-4000-8000-0000000000ff", "link_type": "enables", "weight": 1.0}]', 'wrong', '2026-02-09', '"shared"'),
  ('5eed0000-0000-4000-8000-000000000022', 'src', NULL, 'No document', 'world', '{}', '2026-02-01', '2026-02-01', NULL, '{}', '{}', '[]', NULL, '2026-02-09', NULL);
INSERT INTO sessions (bank_id, session_id, document_id, settings, metadata, watch_state, message_count, last_seq, saved_seq, checking_since, pending_since, save_plan, last_event_at, created_at, updated_at) VALUES
  ('src', 's1', 'doc-1', '{"a": 1.0}', '{}', '{"x": null}', 120, 120, 100, '2026-02-10', '2026-02-10', '{"p": 1}', '2026-02-10', '2026-02-10', '2026-02-10'),
  ('src', 's2', 'not-there', '{}', '{}', '{}', 0, 0, 0, NULL, NULL, NULL, '2026-02-10', '2026-02-10', '2026-02-10');
INSERT INTO session_turns (bank_id, session_id, seq, role, created_at, text, data, message_id)
  SELECT 'src', 's1', i, 'user', '2026-02-10', CASE i WHEN 3 THEN NULL WHEN 4 THEN repeat('long ', 3000) ELSE 'turn ' || i || ' says ünï' END, CASE i WHEN 3 THEN '{"tool": "out", "n": 1e3}'::jsonb ELSE '{}' END, 'm' || i FROM generate_series(1, 120) i;
INSERT INTO session_moments (bank_id, session_id, seq, at, record, thought, thought_seq, thought_number) VALUES
  ('src', 's1', 1, '2026-02-10', '{"r": [1, 2.50]}', '{"t": "x"}', 1, 1), ('src', 's1', 2, '2026-02-10', '{}', 'null', NULL, NULL);
INSERT INTO mental_models (id, bank_id, name, source_query, content, tags, reflect_response, max_tokens, trigger, structured_content, created_at, last_refreshed_at) VALUES
  ('mm-café', 'src', 'The café', 'Who runs it?', 'Anna runs it', '{team}',
   '{"text": "t", "based_on": {"world": [{"id": "5eed0000-0000-4000-8000-000000000001", "text": "x"}, {"id": "5eed0000-0000-4000-8000-0000000000ff"}], "observation": [{"id": "5eed0000-0000-4000-8000-000000000011"}], "directives": []}}',
   2048, '{"refresh_after_consolidation": true}', '{"sections": []}', '2026-02-11', '2026-02-12'),
  ('mm-page', 'src', 'A page', 'q', '{"a": 1}', '{}', NULL, 1024, '{}', NULL, '2026-02-11', '2026-02-11');
INSERT INTO mental_model_history (mental_model_id, bank_id, content, changed_at) VALUES
  ('mm-café', 'src', '{"previous_content": "old", "previous_reflect_response": {"based_on": {"world": [{"id": "5eed0000-0000-4000-8000-000000000001"}]}}}', '2026-02-12'),
  ('mm-café', 'src', '{"previous_content": "older", "previous_reflect_response": null}', '2026-02-11');
INSERT INTO knowledge_pages (id, bank_id, parent_id, kind, name, mental_model_id, sort_order, managed, created_at, updated_at) VALUES
  ('z-folder', 'src', NULL, 'folder', 'Books', NULL, 2, false, '2026-02-11', '2026-02-11'), ('a-page', 'src', 'z-folder', 'page', 'A page', 'mm-page', 1, true, '2026-02-11', '2026-02-12');
INSERT INTO directives (id, bank_id, name, content, priority, is_active, tags, created_at, updated_at) VALUES
  ('5eed0000-0000-4000-8000-0000000000d1', 'src', 'Polite', 'Be polite', 5, true, '{team}', '2026-02-11', '2026-02-11'), ('5eed0000-0000-4000-8000-0000000000d2', 'src', 'Off', 'x', 0, false, '{}', '2026-02-11', '2026-02-11');
INSERT INTO webhooks (id, bank_id, url, secret, event_types, enabled, http_config, created_at, updated_at) VALUES
  ('5eed0000-0000-4000-8000-0000000000e1', 'src', 'http://127.0.0.1:1/hook', 's', '{retain.completed}', false, '{"timeout": 5}', '2026-02-11', '2026-02-11');
INSERT INTO audit_log (id, action, transport, bank_id, started_at, ended_at, request, response, metadata) VALUES
  ('5eed0000-0000-4000-8000-0000000000f1', 'retain', 'http', 'src', '2026-02-11', '2026-02-11', '{"a": "é"}', NULL, '{}');
INSERT INTO llm_requests (id, bank_id, operation, status, started_at, input, output, input_tokens) VALUES
  ('5eed0000-0000-4000-8000-0000000000f2', 'src', 'retain', 'ok', '2026-02-11', '"plain text"', '[1, 2]', 7);
