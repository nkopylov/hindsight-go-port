-- source: 07 §6 allowed set. Starred transitions only for payload-less parents; a delete of a
-- non-terminal row only when it cascaded from the bank (row 12) or for a processing row (row 13).
SELECT seq, schema_name, operation_id, old_status, coalesce(new_status, 'deleted') AS new_status, payload_null
FROM harness._status_log
WHERE NOT (
       (new_status IS NULL AND (old_status IN ('completed', 'failed', 'cancelled', 'processing') OR bank_gone))
    OR (old_status, new_status) IN (('pending', 'processing'), ('pending', 'pending'), ('pending', 'cancelled'),
                                    ('processing', 'completed'), ('processing', 'failed'),
                                    ('processing', 'pending'), ('processing', 'cancelled'),
                                    ('failed', 'pending'), ('cancelled', 'pending'))
    OR (payload_null AND (old_status, new_status) IN (('pending', 'completed'), ('pending', 'failed'),
                                                      ('failed', 'completed'), ('failed', 'failed'),
                                                      ('completed', 'completed')))
)
ORDER BY seq
