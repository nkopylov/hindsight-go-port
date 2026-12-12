-- golden: insert_webhook_delivery_task
-- source: hindsight_api/engine/db/ops_postgresql.py:PostgreSQLOps.insert_webhook_delivery_task
-- statement 1 execute ["00000000-0000-4000-8000-000000000001", "bank-a", "{\"type\": \"webhook_delivery\"}", {"datetime": "2026-03-14T12:00:00+00:00"}]

            INSERT INTO async_operations
              (operation_id, bank_id, operation_type, status, task_payload, result_metadata, created_at, updated_at)
            VALUES ($1, $2, 'webhook_delivery', 'pending', $3::jsonb, '{}'::jsonb, $4, $4)
            
