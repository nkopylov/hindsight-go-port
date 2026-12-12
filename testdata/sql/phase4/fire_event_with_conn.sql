-- golden: fire_event_with_conn
-- source: hindsight_api/webhooks/manager.py:WebhookManager.fire_event_with_conn
-- statement 1 fetch ["bank-a"]

            SELECT id, bank_id, url, secret, event_types, enabled, http_config::text
            FROM webhooks
            WHERE (bank_id = $1 OR bank_id IS NULL) AND enabled = true
            
-- statement 2 execute ["00000000-0000-4000-8000-000000001001", "bank-a", "{\"type\": \"webhook_delivery\", \"operation_id\": \"00000000-0000-4000-8000-000000001001\", \"event_id\": \"00000000-0000-4000-8000-000000001000\", \"bank_id\": \"bank-a\", \"url\": \"http://127.0.0.1:9/hook\", \"secret\": null, \"event_type\": \"retain.completed\", \"payload\": \"{\\\"event_id\\\":\\\"00000000-0000-4000-8000-000000001000\\\",\\\"event\\\":\\\"retain.completed\\\",\\\"bank_id\\\":\\\"bank-a\\\",\\\"operation_id\\\":\\\"00000000-0000-4000-8000-000000000001\\\",\\\"status\\\":\\\"completed\\\",\\\"timestamp\\\":\\\"2026-03-14T12:00:00Z\\\",\\\"data\\\":{\\\"document_id\\\":\\\"d1\\\",\\\"tags\\\":[\\\"shared\\\"],\\\"memory_unit_count\\\":2}}\", \"webhook_id\": \"00000000-0000-4000-8000-000000000002\", \"http_config\": {\"method\": \"POST\", \"timeout_seconds\": 30, \"headers\": {}, \"params\": {}}}", {"datetime": "2026-03-14T12:00:00+00:00"}]

            INSERT INTO async_operations
              (operation_id, bank_id, operation_type, status, task_payload, result_metadata, created_at, updated_at)
            VALUES ($1, $2, 'webhook_delivery', 'pending', $3::jsonb, '{}'::jsonb, $4, $4)
            
