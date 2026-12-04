-- Read-only export of the prod bank for corpus/private (plan P0.15). Run with
-- PGOPTIONS="-c default_transaction_read_only=on" psql -At; prints one JSON document.
BEGIN READ ONLY;
SELECT json_build_object(
  'alembic_version', (SELECT version_num FROM alembic_version),
  'transaction_read_only', current_setting('transaction_read_only'),
  'banks', (SELECT json_agg(json_build_object('bank_id', bank_id, 'name', name, 'kind', kind, 'config', config,
             'disposition', disposition, 'mission', mission, 'created_at', created_at) ORDER BY bank_id) FROM banks),
  'documents', (SELECT json_agg(json_build_object('id', id, 'bank_id', bank_id, 'created_at', created_at,
             'updated_at', updated_at, 'content_hash', content_hash, 'retain_params', retain_params, 'tags', tags,
             'original_text', original_text,
             'chunks', (SELECT count(*) FROM chunks c WHERE c.document_id = d.id AND c.bank_id = d.bank_id),
             'units', (SELECT count(*) FROM memory_units u WHERE u.document_id = d.id AND u.bank_id = d.bank_id))
             ORDER BY created_at, id) FROM documents d),
  'retain_ops', (SELECT json_agg(json_build_object('operation_id', r.operation_id, 'bank_id', r.bank_id,
             'parent_operation_id', r.result_metadata->>'parent_operation_id',
             'created_at', r.created_at, 'completed_at', r.completed_at, 'document_ids', r.result_metadata->'document_ids',
             'items', r.task_payload->'contents') ORDER BY r.created_at, r.operation_id)
             FROM async_operations r WHERE r.operation_type = 'retain'),
  'units', (SELECT json_agg(json_build_object('id', id, 'bank_id', bank_id, 'fact_type', fact_type, 'text', text,
             'document_id', document_id, 'event_date', event_date, 'tags', tags, 'created_at', created_at)
             ORDER BY fact_type, created_at, id) FROM memory_units),
  'entities', (SELECT json_agg(canonical_name ORDER BY canonical_name, id) FROM entities)
);
ROLLBACK;
