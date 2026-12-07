-- Synthetic rows for the memory read comparison (P1.27). The banks mem-fx and mem-bad are created
-- over HTTP first (testdata/http/memories-read.jsonl, setup-* entries).
BEGIN;

INSERT INTO "public".documents (id, bank_id, original_text, created_at, updated_at, tags) VALUES
('doc-fx', 'mem-fx', 'fixture document', '2026-01-01 00:00:00+00', '2026-01-01 00:00:00+00', '{a}');
INSERT INTO "public".chunks (chunk_id, document_id, bank_id, chunk_index, chunk_text, created_at) VALUES
('mem-fx_doc-fx_0', 'doc-fx', 'mem-fx', 0, 'fixture chunk', '2026-01-01 00:00:00+00');

INSERT INTO "public".memory_units (id, bank_id, document_id, chunk_id, text, context, event_date, occurred_start, occurred_end,
    mentioned_at, fact_type, metadata, created_at, updated_at, tags, proof_count, source_memory_ids, consolidated_at,
    consolidation_failed_at, edited_at, observation_scopes) VALUES
('00000000-0000-4000-8027-000000000001', 'mem-fx', 'doc-fx', 'mem-fx_doc-fx_0',
 'Alice works at Google on the AI team since the spring of 2024', 'Work conversation',
 '2026-01-10 09:30:00.123456+00', '2026-01-09 00:00:00+00', '2026-01-11 00:00:00+00', '2026-01-10 09:30:00+00',
 'world', '{"source": "slack", "n": 1.5, "nested": {"z": [1, 2]}}', '2026-01-10 09:30:00+00', '2026-01-10 09:31:00+00',
 '{a,b}', 3, '{}', '2026-01-12 00:00:00+00', NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000002', 'mem-fx', NULL, NULL,
 'Bob likes hiking', NULL, NULL, NULL, NULL, NULL,
 'world', '{}', '2026-01-11 00:00:00+00', '2026-01-11 00:00:00+00', '{}', NULL, NULL, NULL, NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000003', 'mem-fx', NULL, NULL,
 'Ünïcödé experience — Москва', '', '2026-01-12 00:00:00+00', NULL, NULL, '2026-01-10 09:30:00+00',
 'experience', '{}', '2026-01-12 00:00:00+00', '2026-01-12 00:00:00+00', '{b}', 0, '{}', NULL,
 '2026-01-13 00:00:00+00', '2026-01-14 08:00:00.5+00', NULL),
('00000000-0000-4000-8027-000000000004', 'mem-fx', 'doc-fx', NULL,
 'Alice and Bob met in Lisbon', 'trip', '2026-01-13 00:00:00+00', NULL, NULL, '2026-01-10 09:30:00+00',
 'world', '{"k": "v"}', '2026-01-12 00:00:00+00', '2026-01-13 00:00:00+00', '{a}', 1, '{}', NULL, NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000011', 'mem-fx', NULL, NULL,
 'Alice is an engineer at Google', NULL, '2026-01-14 00:00:00+00', NULL, NULL, '2026-01-14 00:00:00+00',
 'observation', '{}', '2026-01-14 00:00:00+00', '2026-01-15 00:00:00+00', '{a}', 2,
 '{00000000-0000-4000-8027-000000000001,00000000-0000-4000-8027-000000000002}', NULL, NULL, NULL,
 '{"tags": ["a"], "mode": "combined"}'),
('00000000-0000-4000-8027-000000000012', 'mem-fx', NULL, NULL,
 'Alice works on AI', 'obs ctx', '2026-01-15 00:00:00+00', NULL, NULL, '2026-01-15 00:00:00+00',
 'observation', '{}', '2026-01-15 00:00:00+00', '2026-01-15 00:00:00+00', '{a,b}', 1,
 '{00000000-0000-4000-8027-000000000001}', NULL, NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000013', 'mem-fx', NULL, NULL,
 'Bob observation with a source that is gone', NULL, NULL, NULL, NULL, '2026-01-16 00:00:00+00',
 'observation', '{}', '2026-01-16 00:00:00+00', '2026-01-16 00:00:00+00', '{}', 1,
 '{00000000-0000-4000-8027-000000000002,00000000-0000-4000-8027-000000000002,00000000-0000-4000-8027-0000000000ff}',
 NULL, NULL, NULL, '[]'),
('00000000-0000-4000-8027-000000000014', 'mem-fx', NULL, NULL,
 'Observation without sources', NULL, NULL, NULL, NULL, '2026-01-17 00:00:00+00',
 'observation', '{}', '2026-01-17 00:00:00+00', '2026-01-17 00:00:00+00', '{}', 1, '{}', NULL, NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000015', 'mem-fx', NULL, NULL,
 'Observation with a null source array', NULL, NULL, NULL, NULL, '2026-01-17 00:00:00+00',
 'observation', '{}', '2026-01-17 00:00:00+00', '2026-01-17 00:00:00+00', '{}', 1, NULL, NULL, NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000021', 'mem-bad', NULL, NULL,
 'list metadata', NULL, NULL, NULL, NULL, NULL,
 'world', '[1, 2]', '2026-01-01 00:00:00+00', '2026-01-01 00:00:00+00', '{}', 1, '{}', NULL, NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000022', 'mem-bad', NULL, NULL,
 'string metadata', NULL, NULL, NULL, NULL, NULL,
 'world', '"plain"', '2026-01-02 00:00:00+00', '2026-01-02 00:00:00+00', '{}', 1, '{}', NULL, NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000023', 'mem-bad', NULL, NULL,
 'observation with odd history', NULL, NULL, NULL, NULL, NULL,
 'observation', '{}', '2026-01-03 00:00:00+00', '2026-01-03 00:00:00+00', '{}', 1, '{00000000-0000-4000-8027-000000000021}',
 NULL, NULL, NULL, NULL),
('00000000-0000-4000-8027-000000000024', 'mem-bad', NULL, NULL,
 'observation with list history', NULL, NULL, NULL, NULL, NULL,
 'observation', '{}', '2026-01-04 00:00:00+00', '2026-01-04 00:00:00+00', '{}', 1, '{00000000-0000-4000-8027-000000000021}',
 NULL, NULL, NULL, NULL);

INSERT INTO "public".invalidated_memory_units (id, bank_id, document_id, text, context, event_date, mentioned_at, fact_type,
    metadata, created_at, updated_at, tags, proof_count, source_memory_ids, invalidation_reason, invalidated_at, entity_ids) VALUES
('00000000-0000-4000-8027-000000000031', 'mem-fx', 'doc-fx', 'Alice worked at Initech', 'old job', '2025-06-01 00:00:00+00',
 '2025-06-01 00:00:00+00', 'world', '{"why": "superseded"}', '2025-06-01 00:00:00+00', '2026-01-20 00:00:00+00', '{a}', 2, '{}',
 'Superseded by a newer fact', '2026-01-20 00:00:00.25+00', '{00000000-0000-4000-8027-0000000000e1}'),
('00000000-0000-4000-8027-000000000032', 'mem-fx', NULL, 'An invalidated observation', NULL, NULL,
 '2025-07-01 00:00:00+00', 'observation', '{}', '2025-07-01 00:00:00+00', '2026-01-21 00:00:00+00', '{}', 1,
 '{00000000-0000-4000-8027-000000000001}', NULL, '2026-01-21 00:00:00+00', NULL);

INSERT INTO "public".entities (id, canonical_name, bank_id, first_seen, last_seen, mention_count) VALUES
('00000000-0000-4000-8027-0000000000e1', 'Alice', 'mem-fx', '2026-01-10 00:00:00+00', '2026-01-13 00:00:00+00', 2),
('00000000-0000-4000-8027-0000000000e2', 'Google', 'mem-fx', '2026-01-10 00:00:00+00', '2026-01-10 00:00:00+00', 1),
('00000000-0000-4000-8027-0000000000e3', 'Zeta', 'mem-fx', '2026-01-15 00:00:00+00', '2026-01-15 00:00:00+00', 1),
('00000000-0000-4000-8027-0000000000e4', 'Bob', 'mem-fx', '2026-01-11 00:00:00+00', '2026-01-13 00:00:00+00', 2);

INSERT INTO "public".unit_entities (unit_id, entity_id) VALUES
('00000000-0000-4000-8027-000000000001', '00000000-0000-4000-8027-0000000000e1'),
('00000000-0000-4000-8027-000000000001', '00000000-0000-4000-8027-0000000000e2'),
('00000000-0000-4000-8027-000000000002', '00000000-0000-4000-8027-0000000000e4'),
('00000000-0000-4000-8027-000000000004', '00000000-0000-4000-8027-0000000000e1'),
('00000000-0000-4000-8027-000000000004', '00000000-0000-4000-8027-0000000000e4'),
('00000000-0000-4000-8027-000000000012', '00000000-0000-4000-8027-0000000000e3');

INSERT INTO "public".memory_links (from_unit_id, to_unit_id, link_type, weight, created_at, bank_id) VALUES
('00000000-0000-4000-8027-000000000001', '00000000-0000-4000-8027-000000000002', 'temporal', 0.5, '2026-01-11 00:00:00+00', 'mem-fx'),
('00000000-0000-4000-8027-000000000002', '00000000-0000-4000-8027-000000000004', 'semantic', 0.875, '2026-01-12 00:00:00+00', 'mem-fx'),
('00000000-0000-4000-8027-000000000001', '00000000-0000-4000-8027-000000000004', 'causes', 0.25, '2026-01-12 00:00:00+00', 'mem-fx'),
('00000000-0000-4000-8027-000000000004', '00000000-0000-4000-8027-000000000003', 'temporal', 1.0, '2026-01-13 00:00:00+00', 'mem-fx'),
('00000000-0000-4000-8027-000000000003', '00000000-0000-4000-8027-000000000001', 'semantic', 0.1, '2026-01-13 00:00:00+00', 'mem-fx');

INSERT INTO "public".observation_history (observation_id, bank_id, content, changed_at) VALUES
('00000000-0000-4000-8027-000000000011', 'mem-fx',
 '{"previous_text": "Alice is an engineer", "previous_tags": ["a"], "previous_occurred_start": null, "previous_occurred_end": null, "previous_mentioned_at": "2026-01-10T09:30:00+00:00", "new_source_memory_ids": ["00000000-0000-4000-8027-000000000001"]}',
 '2026-01-14 00:00:00+00'),
('00000000-0000-4000-8027-000000000011', 'mem-fx',
 '{"previous_text": "Alice is an engineer somewhere", "previous_tags": "ab", "new_source_memory_ids": ["00000000-0000-4000-8027-000000000002", "00000000-0000-4000-8027-000000000001", 5, null, true, {"x": 1}, "00000000-0000-4000-8027-0000000000FF"], "extra": 1}',
 '2026-01-15 00:00:00.5+00'),
('00000000-0000-4000-8027-000000000011', 'mem-fx', '{}', '2026-01-15 00:00:00.5+00'),
('00000000-0000-4000-8027-000000000013', 'mem-fx', '0', '2026-01-16 00:00:00+00'),
('00000000-0000-4000-8027-000000000013', 'mem-fx', 'null', '2026-01-16 00:00:01+00'),
('00000000-0000-4000-8027-000000000013', 'mem-fx', '{"previous_tags": {"k1": 1, "k2": 2}, "new_source_memory_ids": []}', '2026-01-16 00:00:02+00'),
('00000000-0000-4000-8027-000000000001', 'mem-fx', '{"previous_text": "never read"}', '2026-01-16 00:00:00+00'),
('00000000-0000-4000-8027-000000000023', 'mem-bad', '{"previous_tags": 7}', '2026-01-05 00:00:00+00'),
('00000000-0000-4000-8027-000000000024', 'mem-bad', '[1]', '2026-01-05 00:00:00+00');

COMMIT;
