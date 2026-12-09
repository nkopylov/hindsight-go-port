-- Small fixture over the 1.3.0 schema for the hsdump golden test. Every live id comes from
-- gen_random_uuid(), so two loads differ in every id and must dump identically.
-- Times are explicit offsets from T0 = 2026-03-01 09:00:00 UTC (the cluster clock is not frozen).
CREATE FUNCTION pg_temp.t(s float8) RETURNS timestamptz LANGUAGE sql IMMUTABLE
  AS $$ SELECT timestamptz '2026-03-01 09:00:00+00' + make_interval(secs => s) $$;
CREATE TEMP TABLE ids AS
  SELECT n AS name, gen_random_uuid() AS id
  FROM unnest(ARRAY['bk1','bk2','doc1','doc2','e1','e2','e3','mu1','mu2','mu3','mu4','mu5','mu6',
                    'obs1','inv1','mm1','mm2','kf1','kp1','dir1','wh1','op1','op2','op3','ghost']) AS n;
CREATE FUNCTION pg_temp.u(n text) RETURNS uuid LANGUAGE sql STABLE AS $$ SELECT id FROM ids WHERE name = n $$;
CREATE FUNCTION pg_temp.hex(n text) RETURNS text LANGUAGE sql STABLE AS $$ SELECT replace(pg_temp.u(n)::text, '-', '') $$;
CREATE FUNCTION pg_temp.doc(n text) RETURNS text LANGUAGE sql STABLE AS $$ SELECT 'retain_' || pg_temp.u(n)::text $$;
CREATE FUNCTION pg_temp.vec(x real) RETURNS public.vector LANGUAGE sql IMMUTABLE AS $$ SELECT array_fill(x, ARRAY[1536])::public.vector $$;

INSERT INTO public.alembic_version VALUES ('kbtok1a2b3c4');

INSERT INTO public.banks (bank_id, name, created_at, updated_at, internal_id, config, mission) VALUES
  ('alpha', 'Alpha', pg_temp.t(0), pg_temp.t(0), pg_temp.u('bk1'), '{"retain_mission": "family facts"}', 'remember'),
  ('beta', NULL, pg_temp.t(86400), pg_temp.t(86400.5), pg_temp.u('bk2'), '{}', NULL);
INSERT INTO public.bank_aliases VALUES ('alpha-main', 'alpha', pg_temp.t(0), true);

INSERT INTO public.documents (id, bank_id, original_text, content_hash, created_at, updated_at, retain_params, tags) VALUES
  (pg_temp.doc('doc1'), 'alpha', 'Anna moved to Berlin.', 'h1', pg_temp.t(10), pg_temp.t(10),
   '{"event_date": "2025-12-31T23:00:00+00:00", "context": "chat", "duration_ms": 17}', '{family}'),
  (pg_temp.doc('doc2'), 'alpha', 'Klaus lives in München.', 'h2', pg_temp.t(10), pg_temp.t(10), NULL, '{}'),
  ('notes-2026', 'beta', 'Привет, мир.', 'h3', pg_temp.t(86400), pg_temp.t(86400), '{"timestamp": "2026-03-01T10:00:00"}', '{}');

INSERT INTO public.chunks VALUES
  ('alpha_' || pg_temp.doc('doc1') || '_0', pg_temp.doc('doc1'), 'alpha', 0, 'Anna moved to Berlin.', pg_temp.t(10), 'c1'),
  ('alpha_' || pg_temp.doc('doc2') || '_0', pg_temp.doc('doc2'), 'alpha', 0, 'Klaus lives in München.', pg_temp.t(10), 'c2'),
  ('beta_notes-2026_0', 'notes-2026', 'beta', 0, 'Привет, мир.', pg_temp.t(86400), NULL);

INSERT INTO public.entities (id, canonical_name, bank_id, metadata, first_seen, last_seen, mention_count) VALUES
  (pg_temp.u('e1'), 'Anna', 'alpha', '{}', pg_temp.t(10), pg_temp.t(20), 3),
  (pg_temp.u('e2'), 'Berlin', 'alpha', '{}', pg_temp.t(10), pg_temp.t(10), 1),
  (pg_temp.u('e3'), 'Anna', 'beta', '{}', pg_temp.t(86400), pg_temp.t(86400), 1);
INSERT INTO public.entity_cooccurrences VALUES
  (LEAST(pg_temp.u('e1'), pg_temp.u('e2')), GREATEST(pg_temp.u('e1'), pg_temp.u('e2')), 2, pg_temp.t(10));

-- mu1/mu2 differ only through their documents, mu3/mu4 only through an operation id (labelled in a
-- later round), mu5/mu6 not at all (an interchangeable group).
INSERT INTO public.memory_units (id, bank_id, document_id, text, embedding, context, event_date, mentioned_at,
                                 fact_type, metadata, created_at, updated_at, chunk_id, tags, search_vector) VALUES
  (pg_temp.u('mu1'), 'alpha', pg_temp.doc('doc1'), 'Anna moved to Berlin', pg_temp.vec(0.1), 'chat', pg_temp.t(-3600), pg_temp.t(10),
   'world', '{}', pg_temp.t(10), pg_temp.t(10), 'alpha_' || pg_temp.doc('doc1') || '_0', '{family}', to_tsvector('english', 'Anna moved to Berlin')),
  (pg_temp.u('mu2'), 'alpha', pg_temp.doc('doc2'), 'Anna moved to Berlin', pg_temp.vec(0.1), 'chat', pg_temp.t(-3600), pg_temp.t(10),
   'world', '{}', pg_temp.t(10), pg_temp.t(10), 'alpha_' || pg_temp.doc('doc2') || '_0', '{family}', to_tsvector('english', 'Anna moved to Berlin')),
  (pg_temp.u('mu3'), 'alpha', NULL, 'Anna likes tea', pg_temp.vec(0.2), NULL, NULL, pg_temp.t(20),
   'experience', jsonb_build_object('operation_id', pg_temp.u('op1')), pg_temp.t(20), pg_temp.t(20), NULL, '{}', NULL),
  (pg_temp.u('mu4'), 'alpha', NULL, 'Anna likes tea', pg_temp.vec(0.2), NULL, NULL, pg_temp.t(20),
   'experience', jsonb_build_object('operation_id', pg_temp.u('op2')), pg_temp.t(20), pg_temp.t(20), NULL, '{}', NULL),
  (pg_temp.u('mu5'), 'beta', NULL, 'Twin fact', NULL, NULL, NULL, NULL, 'world', '{}', pg_temp.t(86400), pg_temp.t(86400), NULL, '{}', NULL),
  (pg_temp.u('mu6'), 'beta', NULL, 'Twin fact', NULL, NULL, NULL, NULL, 'world', '{}', pg_temp.t(86400), pg_temp.t(86400), NULL, '{}', NULL);
INSERT INTO public.memory_units (id, bank_id, text, embedding, fact_type, metadata, created_at, updated_at, proof_count,
                                 source_memory_ids, observation_scopes, consolidated_at) VALUES
  (pg_temp.u('obs1'), 'alpha', 'Anna lives in Berlin', pg_temp.vec(-0.5), 'observation', '{"elapsed_seconds": 0.4}',
   pg_temp.t(30), pg_temp.t(30), 2, ARRAY[pg_temp.u('mu2'), pg_temp.u('mu1')], '[["family"]]', pg_temp.t(30));
INSERT INTO public.unit_entities VALUES (pg_temp.u('mu1'), pg_temp.u('e1')), (pg_temp.u('mu1'), pg_temp.u('e2'));
INSERT INTO public.memory_links VALUES
  (pg_temp.u('mu1'), pg_temp.u('mu2'), 'semantic', NULL, 0.873456789012345, pg_temp.t(10), 'alpha'),
  (pg_temp.u('mu1'), pg_temp.u('mu3'), 'entity', pg_temp.u('e1'), 1, pg_temp.t(20), 'alpha'),
  (pg_temp.u('mu2'), pg_temp.u('mu1'), 'temporal', NULL, 0.1, pg_temp.t(10), 'alpha');

INSERT INTO public.invalidated_memory_units (id, bank_id, text, fact_type, created_at, updated_at, invalidation_reason,
                                             invalidated_at, entity_ids, source_memory_ids) VALUES
  (pg_temp.u('inv1'), 'alpha', 'Anna lived in Hamburg', 'world', pg_temp.t(5), pg_temp.t(5), 'superseded', pg_temp.t(30),
   ARRAY[pg_temp.u('e1')], NULL);

INSERT INTO public.mental_models (id, bank_id, name, source_query, content, embedding, tags, last_refreshed_at, created_at,
                                  entity_id, observations, links) VALUES
  ('mm-' || pg_temp.hex('mm1'), 'alpha', 'Anna profile', 'Who is Anna?', 'Anna lives in Berlin.', pg_temp.vec(0.3), '{family}',
   pg_temp.t(40), pg_temp.t(40), pg_temp.u('e1'), jsonb_build_object('observations', jsonb_build_array(pg_temp.u('obs1'))), NULL),
  (pg_temp.u('mm2')::text, 'beta', 'Summary', 'Summarise', '', NULL, '{}', pg_temp.t(86400), pg_temp.t(86400), NULL, NULL, '{}');
INSERT INTO public.mental_model_history (mental_model_id, bank_id, content, changed_at) VALUES
  ('mm-' || pg_temp.hex('mm1'), 'alpha', '{"content": "v2"}', pg_temp.t(300)),
  ('mm-' || pg_temp.hex('mm1'), 'alpha', '{"content": "v1"}', pg_temp.t(200));
INSERT INTO public.observation_history (observation_id, bank_id, content, changed_at) VALUES
  (pg_temp.u('obs1'), 'alpha', '{"text": "Anna lived in Hamburg"}', pg_temp.t(150));

INSERT INTO public.knowledge_pages VALUES
  ('kf-' || pg_temp.hex('kf1'), 'alpha', NULL, 'folder', 'People', NULL, 0, false, pg_temp.t(40), pg_temp.t(40)),
  ('kp-' || pg_temp.hex('kp1'), 'alpha', 'kf-' || pg_temp.hex('kf1'), 'page', 'Anna', 'mm-' || pg_temp.hex('mm1'), 1, true, pg_temp.t(40), pg_temp.t(40));

INSERT INTO public.directives VALUES
  (pg_temp.u('dir1'), 'alpha', 'tone', 'Be brief.', 5, true, '{style}', pg_temp.t(1), pg_temp.t(1));
INSERT INTO public.webhooks VALUES
  (pg_temp.u('wh1'), NULL, 'http://127.0.0.1:9/hook', 's3cret', '{retain.completed}', true, pg_temp.t(2), pg_temp.t(2),
   '{"timeout_ms": 500, "headers": {"X-A": "1"}}');

INSERT INTO public.async_operations (operation_id, bank_id, operation_type, status, created_at, updated_at, completed_at,
                                     error_message, result_metadata, worker_id, claimed_at, retry_count, task_payload,
                                     next_retry_at, serialization_key) VALUES
  (pg_temp.u('op1'), 'alpha', 'retain', 'completed', pg_temp.t(10), pg_temp.t(12.25), pg_temp.t(12.25), NULL,
   jsonb_build_object('document_id', pg_temp.doc('doc1'), 'items', 2, 'elapsed_seconds', 1.2,
                      'index', 'idx_mu_emb_worl_' || substr(pg_temp.hex('bk1'), 1, 16)),
   'host-123:4567', pg_temp.t(11), 0, '{"bank_id": "alpha", "contents": [{"content": "Anna moved to Berlin."}]}', NULL, NULL),
  (pg_temp.u('op2'), 'alpha', 'consolidation', 'failed', pg_temp.t(20), pg_temp.t(25), NULL,
   E'ValueError: bad json\n\nTraceback:\nTraceback (most recent call last):\n  File "x.py", line 1, in f\nValueError: bad json',
   jsonb_build_object('parent_operation_id', pg_temp.u('op3'), 'last_retry_error', E'TimeoutError\n\nTraceback:\n  File "y.py"'),
   NULL, NULL, 1, jsonb_build_object('deleted_unit', pg_temp.u('ghost')), NULL, 'alpha:consolidation'),
  (pg_temp.u('op3'), 'beta', 'batch_retain', 'failed', pg_temp.t(86400), pg_temp.t(86401), pg_temp.t(86401),
   'orphaned batch_retain parent: no child sub-batches were persisted', '{}', NULL, NULL, 0, NULL, NULL, NULL);

INSERT INTO public.llm_requests (bank_id, operation, scope, trace_id, span_id, provider, model, status, started_at, ended_at,
                                 duration_ms, input_tokens, output_tokens, cached_tokens, total_tokens, input, output, llm_info) VALUES
  ('alpha', 'retain', 'fact_extraction', md5(random()::text), md5(random()::text), 'openrouter', 'openai/gpt-6-luna', 'success',
   pg_temp.t(10), pg_temp.t(11), 812, 100, 20, 0, 120, '{"messages": []}', '{"text": "x"}', '{"finish_reason": "stop"}'),
  ('alpha', 'retain', 'fact_extraction', md5(random()::text), md5(random()::text), 'openrouter', 'openai/gpt-6-luna', 'success',
   pg_temp.t(10), pg_temp.t(12), 1490, 100, 20, 0, 120, '{"messages": []}', '{"text": "y"}', NULL),
  ('alpha', 'retain', 'embedding_document', md5(random()::text), md5(random()::text), 'openai', 'openai/text-embedding-3-small', 'success',
   pg_temp.t(13), pg_temp.t(14), 90, 42, NULL, NULL, 42, '{"texts": []}', NULL, '{"input_count": 3, "request": {"dimensions": 1536}}'),
  (NULL, NULL, 'verification', md5(random()::text), md5(random()::text), 'openrouter', 'openai/gpt-6-luna', 'success',
   pg_temp.t(0), pg_temp.t(1), 300, 5, 1, 0, 6, '{"messages": []}', '{"text": "ok"}', NULL);

INSERT INTO public.audit_log (action, transport) VALUES ('excluded', 'http');
