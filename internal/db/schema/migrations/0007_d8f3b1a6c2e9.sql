UPDATE {{.Schema}}.sessions
SET verdicts = (verdicts - 'not_needed')
    || jsonb_build_object('all_clear', COALESCE((verdicts->>'all_clear')::int, 0) + (verdicts->>'not_needed')::int)
WHERE verdicts ? 'not_needed';

UPDATE {{.Schema}}.session_moments
SET thought = jsonb_set(thought, '{feedback,verdict}', '"all_clear"'::jsonb)
WHERE thought #>> '{feedback,verdict}' = 'not_needed';

UPDATE {{.Schema}}.sessions
SET verdicts = (verdicts - 'wrong')
    || jsonb_build_object('outdated', COALESCE((verdicts->>'outdated')::int, 0) + (verdicts->>'wrong')::int)
WHERE verdicts ? 'wrong';

UPDATE {{.Schema}}.session_moments
SET thought = jsonb_set(thought, '{feedback,verdict}', '"outdated"'::jsonb)
WHERE thought #>> '{feedback,verdict}' = 'wrong';

UPDATE {{.Schema}}.session_moments
SET thought = (thought - 'handed_at') || jsonb_build_object('delivered_at', thought->'handed_at')
WHERE thought ? 'handed_at';
