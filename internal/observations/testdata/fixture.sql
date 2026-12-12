-- Synthetic facts, observations and history for the observation-route comparison (P4.23). The banks
-- ob-fx, ob-off and ob-big are created over HTTP first.
BEGIN;

INSERT INTO "public".documents (id, bank_id, original_text, tags, created_at, updated_at) VALUES
('doc-1', 'ob-fx', 'one', '{}', '2026-02-20 10:00:00+00', '2026-02-20 10:00:00+00'),
('doc-2', 'ob-fx', 'two', '{a}', '2026-02-21 10:00:00+00', '2026-02-21 10:00:00+00'),
('doc-3', 'ob-off', 'three', '{}', '2026-02-22 10:00:00+00', '2026-02-22 10:00:00+00');

INSERT INTO "public".memory_units (id, bank_id, document_id, text, fact_type, tags, created_at, updated_at, consolidated_at, consolidation_failed_at) VALUES
('00000000-0000-4000-8000-0000000b0001', 'ob-fx', 'doc-1', 'f1', 'world',      '{a}',   '2026-02-20 10:00:01+00', '2026-02-20 10:00:01+00', '2026-02-25 10:00:00+00', NULL),
('00000000-0000-4000-8000-0000000b0002', 'ob-fx', 'doc-1', 'f2', 'world',      '{a,b}', '2026-02-20 10:00:02+00', '2026-02-20 10:00:02+00', '2026-02-25 10:00:00+00', NULL),
('00000000-0000-4000-8000-0000000b0003', 'ob-fx', 'doc-2', 'f3', 'experience', '{}',    '2026-02-21 10:00:03+00', '2026-02-21 10:00:03+00', '2026-02-25 10:00:00+00', NULL),
('00000000-0000-4000-8000-0000000b0004', 'ob-fx', NULL,    'f4', 'world',      '{b}',   '2026-02-21 10:00:04+00', '2026-02-21 10:00:04+00', '2026-02-25 10:00:00+00', '2026-02-25 10:00:00+00'),
('00000000-0000-4000-8000-0000000b0005', 'ob-fx', NULL,    'f5', 'experience', '{c}',   '2026-02-21 10:00:05+00', '2026-02-21 10:00:05+00', NULL,                     '2026-02-25 11:00:00+00'),
('00000000-0000-4000-8000-0000000b0006', 'ob-fx', NULL,    'f6', 'world',      '{}',    '2026-02-21 10:00:06+00', '2026-02-21 10:00:06+00', NULL,                     NULL),
('00000000-0000-4000-8000-0000000b0007', 'ob-off', 'doc-3', 'f7', 'world',     '{}',    '2026-02-22 10:00:07+00', '2026-02-22 10:00:07+00', '2026-02-25 10:00:00+00', NULL),
('00000000-0000-4000-8000-0000000b0008', 'ob-off', NULL,    'f8', 'world',     '{}',    '2026-02-22 10:00:08+00', '2026-02-22 10:00:08+00', '2026-02-25 10:00:00+00', '2026-02-25 12:00:00+00');

INSERT INTO "public".memory_units (id, bank_id, text, fact_type, tags, proof_count, source_memory_ids, created_at, updated_at) VALUES
('00000000-0000-4000-8000-0000000b0101', 'ob-fx',  'o1', 'observation', '{a}',         2, '{00000000-0000-4000-8000-0000000b0001,00000000-0000-4000-8000-0000000b0002}', '2026-02-25 10:00:00+00', '2026-02-25 10:00:00+00'),
('00000000-0000-4000-8000-0000000b0102', 'ob-fx',  'o2', 'observation', '{a,b}',       1, '{00000000-0000-4000-8000-0000000b0002}', '2026-02-25 10:00:01+00', '2026-02-25 10:00:01+00'),
('00000000-0000-4000-8000-0000000b0103', 'ob-fx',  'o3', 'observation', '{}',          1, '{00000000-0000-4000-8000-0000000b0003}', '2026-02-25 10:00:02+00', '2026-02-25 10:00:02+00'),
('00000000-0000-4000-8000-0000000b0104', 'ob-fx',  'o4', 'observation', '{b,a}',       1, '{00000000-0000-4000-8000-0000000b0001}', '2026-02-25 10:00:03+00', '2026-02-25 10:00:03+00'),
('00000000-0000-4000-8000-0000000b0105', 'ob-fx',  'o5', 'observation', '{"x y",Ünï}', 1, '{00000000-0000-4000-8000-0000000b0004}', '2026-02-25 10:00:04+00', '2026-02-25 10:00:04+00'),
('00000000-0000-4000-8000-0000000b0106', 'ob-off', 'o6', 'observation', '{}',          1, '{00000000-0000-4000-8000-0000000b0007}', '2026-02-25 10:00:05+00', '2026-02-25 10:00:05+00');

INSERT INTO "public".observation_history (observation_id, bank_id, content, changed_at) VALUES
('00000000-0000-4000-8000-0000000b0101', 'ob-fx', '{"previous_text": "o1 old", "previous_tags": ["a"], "previous_source_memory_ids": ["00000000-0000-4000-8000-0000000b0001"], "new_source_memory_ids": ["00000000-0000-4000-8000-0000000b0002"]}', '2026-02-25 10:00:00+00'),
('00000000-0000-4000-8000-0000000b0102', 'ob-fx', '{"previous_text": "o2 old", "previous_tags": ["a", "b"], "previous_source_memory_ids": [], "new_source_memory_ids": ["00000000-0000-4000-8000-0000000b0002"]}', '2026-02-25 10:00:01+00'),
('00000000-0000-4000-8000-0000000b0106', 'ob-off', '{"previous_text": "o6 old", "previous_tags": [], "previous_source_memory_ids": [], "new_source_memory_ids": ["00000000-0000-4000-8000-0000000b0007"]}', '2026-02-25 10:00:05+00');

-- ob-big: 40 observations over 14 scopes, several sharing a count, tag order varying within a scope.
INSERT INTO "public".memory_units (id, bank_id, text, fact_type, tags, proof_count, source_memory_ids, created_at, updated_at)
SELECT ('00000000-0000-4000-8000-0000000c' || lpad(n::text, 4, '0'))::uuid, 'ob-big', 'big ' || n, 'observation',
       CASE n % 14
           WHEN 0 THEN '{}'::varchar[]
           WHEN 1 THEN ARRAY['team:a']::varchar[]
           WHEN 2 THEN ARRAY['team:b']::varchar[]
           WHEN 3 THEN ARRAY['team:a', 'user:x']::varchar[]
           WHEN 4 THEN ARRAY['user:x', 'team:a']::varchar[]
           WHEN 5 THEN ARRAY['project:apollo']::varchar[]
           WHEN 6 THEN ARRAY['project:zeus', 'team:b']::varchar[]
           WHEN 7 THEN ARRAY['seed:x']::varchar[]
           WHEN 8 THEN ARRAY['builtin-memory:profile']::varchar[]
           WHEN 9 THEN ARRAY['Team:A']::varchar[]
           WHEN 10 THEN ARRAY['team:a', 'team:b', 'user:y']::varchar[]
           WHEN 11 THEN ARRAY['user:y']::varchar[]
           WHEN 12 THEN ARRAY['z']::varchar[]
           ELSE ARRAY['a b']::varchar[]
       END,
       1, '{}'::uuid[], '2026-02-26 00:00:00+00'::timestamptz + n * interval '1 second', '2026-02-26 00:00:00+00'
FROM generate_series(1, 40) AS n;

UPDATE "public".banks SET last_consolidated_at = '2026-02-25 10:00:00+00' WHERE bank_id IN ('ob-fx', 'ob-off', 'ob-big');

COMMIT;
