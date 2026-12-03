BEGIN READ ONLY;
\pset format aligned
\echo ==== other tables
SELECT 'knowledge_pages' t, count(*) FROM knowledge_pages UNION ALL
SELECT 'mental_model_history', count(*) FROM mental_model_history UNION ALL
SELECT 'bank_stats_cache', count(*) FROM bank_stats_cache UNION ALL
SELECT 'entity_maintenance_queue', count(*) FROM entity_maintenance_queue UNION ALL
SELECT 'graph_maintenance_queue', count(*) FROM graph_maintenance_queue UNION ALL
SELECT 'file_storage', count(*) FROM file_storage UNION ALL
SELECT 'kb_documents', count(*) FROM kb_documents UNION ALL
SELECT 'kb_passages', count(*) FROM kb_passages UNION ALL
SELECT 'kb_passage_vectors', count(*) FROM kb_passage_vectors UNION ALL
SELECT 'kb_staged_passages', count(*) FROM kb_staged_passages UNION ALL
SELECT 'kb_staged_passage_vectors', count(*) FROM kb_staged_passage_vectors;
SELECT version_num FROM alembic_version;
\echo ==== bank
SELECT bank_id, name, kind, disposition, length(mission) AS mission_len, created_at, updated_at, last_consolidated_at, mission_changed_at FROM banks;
SELECT bank_id, jsonb_pretty(config) FROM banks;
\echo ==== memory_units by fact_type
SELECT fact_type, count(*), count(embedding) emb, min(vector_dims(embedding)) mind, max(vector_dims(embedding)) maxd,
  count(*) FILTER (WHERE consolidated_at IS NOT NULL) consolidated, count(*) FILTER (WHERE consolidation_failed_at IS NOT NULL) consfail,
  count(*) FILTER (WHERE observation_scopes IS NOT NULL) obs_scopes, count(*) FILTER (WHERE search_vector IS NOT NULL) tsv,
  count(*) FILTER (WHERE cardinality(tags)>0) tagged, count(*) FILTER (WHERE document_id IS NULL) nodoc,
  count(*) FILTER (WHERE text_signals IS NOT NULL) signals, count(*) FILTER (WHERE edited_at IS NOT NULL) edited,
  min(created_at), max(created_at)
FROM memory_units GROUP BY 1 ORDER BY 1;
SELECT DISTINCT observation_scopes FROM memory_units WHERE observation_scopes IS NOT NULL LIMIT 10;
SELECT fact_type, min(proof_count), max(proof_count), avg(cardinality(source_memory_ids))::numeric(6,2) avg_src FROM memory_units GROUP BY 1;
\echo ==== links
SELECT link_type, count(*) n, count(*) FILTER (WHERE from_unit_id=to_unit_id) self_links, min(weight), max(weight), count(entity_id) with_entity FROM memory_links GROUP BY 1 ORDER BY 1;
\echo ==== documents and chunks
SELECT d.id, d.created_at, d.updated_at, length(d.original_text) len, cardinality(d.tags) ntags, d.retain_params IS NOT NULL has_params, (SELECT count(*) FROM chunks c WHERE c.document_id=d.id AND c.bank_id=d.bank_id) nchunks, (SELECT count(*) FROM memory_units m WHERE m.document_id=d.id) nunits FROM documents d ORDER BY d.created_at;
SELECT DISTINCT jsonb_object_keys(retain_params) FROM documents WHERE retain_params IS NOT NULL;
SELECT id, retain_params - 'content' - 'context' AS params FROM documents ORDER BY created_at;
SELECT max(length(chunk_text)), avg(length(chunk_text))::int FROM chunks;
\echo ==== async ops
SELECT operation_type, status, count(*), max(retry_count) maxretry, count(*) FILTER (WHERE task_payload IS NULL) nopayload, count(*) FILTER (WHERE error_message IS NOT NULL) witherr FROM async_operations GROUP BY 1,2 ORDER BY 1,2;
SELECT DISTINCT jsonb_object_keys(result_metadata) FROM async_operations;
SELECT operation_type, status, left(error_message,160) FROM async_operations WHERE error_message IS NOT NULL;
SELECT min(created_at), max(created_at) FROM async_operations;
\echo ==== llm_requests
SELECT operation, scope, provider, model, status, count(*), min(started_at), max(started_at) FROM llm_requests GROUP BY 1,2,3,4,5;
\echo ==== invariants I1..I9
SELECT 'I1' inv, count(*) FROM async_operations WHERE status='processing' AND (worker_id IS NULL OR claimed_at IS NULL)
UNION ALL SELECT 'I2', count(*) FROM async_operations WHERE status='pending' AND (worker_id IS NOT NULL OR claimed_at IS NOT NULL)
UNION ALL SELECT 'I5', count(*) FROM async_operations WHERE task_payload IS NULL AND status='processing'
UNION ALL SELECT 'I6', count(*) FROM async_operations WHERE status='completed' AND (completed_at IS NULL OR error_message IS NOT NULL)
UNION ALL SELECT 'I7', count(*) FROM async_operations WHERE retry_count < 0
UNION ALL SELECT 'I8', count(*) FROM async_operations c LEFT JOIN async_operations p ON p.operation_id::text = c.result_metadata->>'parent_operation_id'
  WHERE c.result_metadata ? 'parent_operation_id' AND (p.operation_id IS NULL OR p.bank_id <> c.bank_id)
UNION ALL SELECT 'I9', count(*) FROM async_operations p
  WHERE p.operation_type='batch_retain' AND p.task_payload IS NULL AND p.status IN ('pending','processing')
  AND EXISTS (SELECT 1 FROM async_operations c WHERE c.result_metadata->>'parent_operation_id'=p.operation_id::text)
  AND NOT EXISTS (SELECT 1 FROM async_operations c WHERE c.result_metadata->>'parent_operation_id'=p.operation_id::text AND c.status IN ('pending','processing'));
\echo ==== owned non-processing rows by status (I2 broadened)
SELECT status, count(*) FILTER (WHERE worker_id IS NOT NULL) w, count(*) FILTER (WHERE claimed_at IS NOT NULL) c FROM async_operations GROUP BY 1;
\echo ==== graph invariants
SELECT 'obs source missing/other bank' chk, count(*) FROM memory_units o CROSS JOIN LATERAL unnest(o.source_memory_ids) s(id) LEFT JOIN memory_units m ON m.id=s.id WHERE o.fact_type='observation' AND (m.id IS NULL OR m.bank_id<>o.bank_id)
UNION ALL SELECT 'link end missing', count(*) FROM memory_links l LEFT JOIN memory_units a ON a.id=l.from_unit_id LEFT JOIN memory_units b ON b.id=l.to_unit_id WHERE a.id IS NULL OR b.id IS NULL
UNION ALL SELECT 'link cross bank', count(*) FROM memory_links l JOIN memory_units a ON a.id=l.from_unit_id JOIN memory_units b ON b.id=l.to_unit_id WHERE a.bank_id<>l.bank_id OR b.bank_id<>l.bank_id
UNION ALL SELECT 'temporal weight out of [0.3,1]', count(*) FROM memory_links WHERE link_type='temporal' AND (weight<0.3 OR weight>1)
UNION ALL SELECT 'obs proof_count<>n_sources', count(*) FROM memory_units WHERE fact_type='observation' AND proof_count IS DISTINCT FROM cardinality(source_memory_ids);
\echo ==== routines
SELECT n.nspname, p.proname FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND p.proname NOT LIKE 'vector%' AND p.proname NOT LIKE 'gin_%' AND p.proname NOT LIKE 'gtrgm%' AND p.proname NOT LIKE 'gbt%' ORDER BY 1,2;
SELECT count(*) AS schemas_with_pending_work FROM pg_proc WHERE proname='schemas_with_pending_work';
SELECT nspname FROM pg_namespace WHERE nspname NOT LIKE 'pg\_%' AND nspname<>'information_schema';
\echo ==== settings
SELECT name, setting, source FROM pg_settings WHERE name IN ('fsync','shared_buffers','work_mem','max_connections','TimeZone','default_text_search_config','synchronous_commit','full_page_writes','server_version');
SELECT pg_size_pretty(pg_database_size('hindsight'));
SELECT indexrelid::regclass, indisvalid FROM pg_index WHERE indrelid='memory_units'::regclass AND indexrelid::regclass::text LIKE 'idx_mu_emb%';
ROLLBACK;
