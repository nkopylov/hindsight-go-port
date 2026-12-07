-- source: 03 §5.3; upstream adds this FK only in the first schema migrated in a database
-- severity: info
SELECT current_schema() AS schema_name, 'invalidated_mu_document_fkey absent' AS note
WHERE NOT EXISTS (SELECT 1 FROM pg_constraint
                  WHERE conname = 'invalidated_mu_document_fkey'
                    AND conrelid = 'invalidated_memory_units'::regclass)
