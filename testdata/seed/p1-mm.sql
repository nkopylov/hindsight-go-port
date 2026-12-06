-- Synthetic rows of the phase-1 seed (plan P1.24, deviation H1-02): mental models whose stored
-- grounding cites facts and observations of the seed run, their refresh history, and
-- observation_history snapshots. Columns follow schema 1.3.0; times and ids are fixed so a rerun
-- dumps the same. Applied by make-p1-seed.sh after the reference run.

CREATE TEMP TABLE p1_cite AS
SELECT d.document_id,
       jsonb_agg(jsonb_build_object('id', f.id::text, 'text', f.text, 'type', f.fact_type, 'context', f.context)
                 ORDER BY f.text) AS facts
FROM (VALUES ('trip-notes'), ('rezept-kuchen'), ('work-memo')) AS d(document_id)
JOIN LATERAL (
    SELECT id, text, fact_type, context FROM memory_units
    WHERE bank_id = 'p1-docs' AND document_id = d.document_id AND fact_type = 'world'
    ORDER BY text LIMIT 3
) f ON true
GROUP BY d.document_id;

CREATE TEMP TABLE p1_obs AS
SELECT jsonb_agg(jsonb_build_object('id', o.id::text, 'text', o.text, 'type', 'observation', 'context', o.context)
                 ORDER BY o.text) AS facts
FROM (
    SELECT id, text, context FROM memory_units o
    WHERE bank_id = 'p1-docs' AND fact_type = 'observation'
      AND source_memory_ids && (SELECT array_agg(id) FROM memory_units
                                WHERE bank_id = 'p1-docs' AND document_id = 'trip-notes')
    ORDER BY text LIMIT 2
) o;

INSERT INTO mental_models (id, bank_id, name, source_query, content, tags, last_refreshed_at, created_at,
                           reflect_response, max_tokens, trigger, last_refreshed_source_query, description)
SELECT 'mm-trip', 'p1-docs', 'Lisbon trip', 'What happened on the Lisbon trip?',
       'Wilhelmina Corvell spent a week in Lisbon with her cousin Teodoro.', ARRAY['travel']::varchar[],
       '2026-02-20 21:10:00+00', '2026-02-20 21:05:00+00',
       jsonb_build_object('text', 'Wilhelmina Corvell spent a week in Lisbon with her cousin Teodoro.',
                          'based_on', jsonb_build_object('world', c.facts, 'observation', (SELECT facts FROM p1_obs))),
       2048, '{"refresh_after_consolidation": true}', 'What happened on the Lisbon trip?', 'Trip summary'
FROM p1_cite c WHERE c.document_id = 'trip-notes';

INSERT INTO mental_models (id, bank_id, name, source_query, content, tags, last_refreshed_at, created_at,
                           reflect_response, max_tokens, trigger, last_refreshed_source_query)
SELECT 'mm-kitchen', 'p1-docs', 'Baking plans', 'What is Grete baking?',
       'Grete Hollenbach bakes a plum cake on Sunday.', ARRAY['kitchen']::varchar[],
       '2026-02-20 21:12:00+00', '2026-02-20 21:06:00+00',
       jsonb_build_object('text', 'Grete Hollenbach bakes a plum cake on Sunday.',
                          'based_on', jsonb_build_object('world', c.facts)),
       1024, '{"refresh_after_consolidation": false, "refresh_cron": "0 6 * * *"}', 'What is Grete baking?'
FROM p1_cite c WHERE c.document_id = 'rezept-kuchen';

INSERT INTO mental_models (id, bank_id, name, source_query, content, last_refreshed_at, created_at,
                           reflect_response, trigger)
SELECT 'mm-manual', 'p1-docs', 'Harbour review', 'When is the harbour review?',
       'The harbour review moved to the twelfth of March.',
       '2026-02-20 21:14:00+00', '2026-02-20 21:07:00+00',
       jsonb_build_object('text', 'The harbour review moved to the twelfth of March.',
                          'based_on', jsonb_build_object('world', c.facts)),
       '{"refresh_after_consolidation": false}'
FROM p1_cite c WHERE c.document_id = 'work-memo';

INSERT INTO mental_model_history (mental_model_id, bank_id, content, changed_at)
VALUES ('mm-trip', 'p1-docs',
        '{"previous_content": "Wilhelmina Corvell visited Lisbon.", "previous_reflect_response": {"text": "Wilhelmina Corvell visited Lisbon.", "based_on": {}}}',
        '2026-02-20 21:10:00+00');

-- Two snapshots of one observation built on the session log: the older added a fact that no
-- longer exists, the newer added the observation's current source.
WITH o AS (
    SELECT id, text, tags, source_memory_ids FROM memory_units
    WHERE bank_id = 'p1-docs' AND fact_type = 'observation'
      AND source_memory_ids && (SELECT array_agg(id) FROM memory_units
                                WHERE bank_id = 'p1-docs' AND document_id = 'session-log')
    ORDER BY text LIMIT 1
)
INSERT INTO observation_history (observation_id, bank_id, content, changed_at)
SELECT o.id, 'p1-docs', h.content, h.changed_at FROM o, LATERAL (VALUES
    (jsonb_build_object('previous_text', 'Saskia Thistlewood rents an allotment.', 'previous_tags', '[]'::jsonb,
                        'previous_occurred_start', NULL, 'previous_occurred_end', NULL,
                        'previous_mentioned_at', '2026-02-20T10:00:00+00:00',
                        'new_source_memory_ids', '["00000000-0000-4000-8000-00000000dead", "not-a-uuid"]'::jsonb),
     timestamptz '2026-02-20 21:20:00+00'),
    (jsonb_build_object('previous_text', 'Saskia Thistlewood rents an allotment near the town hall.',
                        'previous_tags', to_jsonb(o.tags),
                        'previous_occurred_start', '2026-02-20T10:00:00+00:00', 'previous_occurred_end', NULL,
                        'previous_mentioned_at', '2026-02-20T11:00:00+00:00',
                        'new_source_memory_ids', to_jsonb(ARRAY(SELECT x::text FROM unnest(o.source_memory_ids) x))),
     timestamptz '2026-02-20 21:25:00+00')
) AS h(content, changed_at);

DROP TABLE p1_cite;
DROP TABLE p1_obs;
