BEGIN READ ONLY;
SHOW transaction_read_only;
\echo ==== exact counts
SELECT 'banks' t, count(*) FROM banks UNION ALL
SELECT 'memory_units', count(*) FROM memory_units UNION ALL
SELECT 'memory_units family', count(*) FROM memory_units WHERE bank_id='family' UNION ALL
SELECT 'memory_links', count(*) FROM memory_links UNION ALL
SELECT 'entities', count(*) FROM entities UNION ALL
SELECT 'unit_entities', count(*) FROM unit_entities UNION ALL
SELECT 'entity_cooccurrences', count(*) FROM entity_cooccurrences UNION ALL
SELECT 'documents', count(*) FROM documents UNION ALL
SELECT 'chunks', count(*) FROM chunks UNION ALL
SELECT 'async_operations', count(*) FROM async_operations UNION ALL
SELECT 'observation_history', count(*) FROM observation_history UNION ALL
SELECT 'llm_requests', count(*) FROM llm_requests UNION ALL
SELECT 'audit_log', count(*) FROM audit_log UNION ALL
SELECT 'invalidated_memory_units', count(*) FROM invalidated_memory_units UNION ALL
SELECT 'mental_models', count(*) FROM mental_models UNION ALL
SELECT 'directives', count(*) FROM directives UNION ALL
SELECT 'webhooks', count(*) FROM webhooks UNION ALL
SELECT 'attachments', count(*) FROM attachments UNION ALL
SELECT 'bank_aliases', count(*) FROM bank_aliases;
\echo ==== tables list
SELECT table_name FROM information_schema.tables WHERE table_schema='public' AND table_type='BASE TABLE' ORDER BY 1;
ROLLBACK;
