-- Synthetic async_operations rows of the phase-1 seed (plan P1.24): states the worker-on run does
-- not leave behind (failed, cancelled, pending, a batch parent with a failed and a cancelled
-- child) and document_events edge cases for the history route. Fixed ids and times.

INSERT INTO async_operations (operation_id, bank_id, operation_type, status, created_at, updated_at, completed_at,
                              error_message, result_metadata, task_payload, retry_count)
VALUES
    ('00000000-0000-4000-8000-000000000101', 'p1-docs', 'retain', 'failed',
     '2026-02-20 21:30:00+00', '2026-02-20 21:31:00+00', NULL,
     E'RuntimeError: provider down\n\nTraceback (most recent call last):\n  File "worker.py", line 1',
     '{"items_count": 1, "document_id": "trip-notes"}',
     '{"type": "retain", "bank_id": "p1-docs", "contents": [{"content": "Retry me.", "document_id": "trip-notes"}]}', 1),
    ('00000000-0000-4000-8000-000000000102', 'p1-docs', 'consolidation', 'cancelled',
     '2026-02-20 21:32:00+00', '2026-02-20 21:33:00+00', NULL,
     NULL, '{}', '{"type": "consolidation", "bank_id": "p1-docs"}', 0),
    ('00000000-0000-4000-8000-000000000103', 'p1-docs', 'consolidation', 'pending',
     '2026-02-20 21:34:00+00', '2026-02-20 21:34:00+00', NULL,
     NULL,
     '{"document_events": [
        {"document_id": "trip-notes", "kind": "fact_deleted", "created_at": "2026-02-20T21:34:00.123456Z",
         "fact_id": "00000000-0000-4000-8000-00000000beef", "facts_added": 0, "facts_removed": 1,
         "observations_created": {"count": 0, "ids": []}, "observations_updated": {"count": 0, "ids": []},
         "observations_removed": {"count": 2, "ids": ["00000000-0000-4000-8000-0000000000b1", "00000000-0000-4000-8000-0000000000b2"]}},
        {"document_id": "journal/2026/02", "kind": "retag", "created_at": "2026-02-20T21:34:00Z"},
        {"document_id": "trip-notes", "kind": "fact_edited", "created_at": "2026-02-20T21:33:30+00:00",
         "fact_id": "00000000-0000-4000-8000-00000000cafe"}
      ]}',
     '{"type": "consolidation", "bank_id": "p1-docs"}', 0),
    ('00000000-0000-4000-8000-000000000110', 'p1-docs', 'batch_retain', 'pending',
     '2026-02-20 21:35:00+00', '2026-02-20 21:35:00+00', NULL,
     NULL, '{"items_count": 2, "total_tokens": 20, "num_sub_batches": 2, "is_parent": true}', NULL, 0),
    ('00000000-0000-4000-8000-000000000111', 'p1-docs', 'retain', 'failed',
     '2026-02-20 21:35:00+00', '2026-02-20 21:36:00+00', NULL,
     'TimeoutError',
     '{"items_count": 1, "parent_operation_id": "00000000-0000-4000-8000-000000000110", "sub_batch_index": 0, "total_sub_batches": 2, "document_id": "parent-a"}',
     '{"type": "retain", "bank_id": "p1-docs", "contents": [{"content": "Parent child A.", "document_id": "parent-a"}]}', 0),
    ('00000000-0000-4000-8000-000000000112', 'p1-docs', 'retain', 'cancelled',
     '2026-02-20 21:35:00+00', '2026-02-20 21:36:00+00', NULL,
     NULL,
     '{"items_count": 1, "parent_operation_id": "00000000-0000-4000-8000-000000000110", "sub_batch_index": 1, "total_sub_batches": 2, "document_id": "parent-b"}',
     '{"type": "retain", "bank_id": "p1-docs", "contents": [{"content": "Parent child B.", "document_id": "parent-b"}]}', 0),
    ('00000000-0000-4000-8000-000000000120', 'p1-other', 'consolidation', 'completed',
     '2026-02-20 21:37:00+00', '2026-02-20 21:37:00+00', '2026-02-20 21:37:00+00',
     NULL,
     '{"document_events": [{"document_id": "trip-notes", "kind": "consolidation", "created_at": "2026-02-20T21:37:00Z"}]}',
     NULL, 0);
