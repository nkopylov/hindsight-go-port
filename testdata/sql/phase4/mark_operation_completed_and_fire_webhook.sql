-- golden: mark_operation_completed_and_fire_webhook
-- source: hindsight_api/engine/memory_engine.py:MemoryEngine._mark_operation_completed_and_fire_webhook
-- statement 1 fetchrow ["00000000-0000-4000-8000-000000000001"]

                        UPDATE public.async_operations
                        SET status = 'completed', error_message = NULL, updated_at = NOW(), completed_at = NOW()
                        WHERE operation_id = $1 AND status NOT IN ('completed', 'failed', 'cancelled')
                        RETURNING operation_id
                        
-- statement 2 fetchrow ["00000000-0000-4000-8000-000000000001"]

                SELECT result_metadata, bank_id
                FROM public.async_operations
                WHERE operation_id = $1
                
-- statement 3 fetch ["bank-a"]

            SELECT id, bank_id, url, secret, event_types, enabled, http_config::text
            FROM "public".webhooks
            WHERE (bank_id = $1 OR bank_id IS NULL) AND enabled = true
            
-- statement 4 execute ["00000000-0000-4000-8000-000000001001", "bank-a", "{\"type\": \"webhook_delivery\", \"operation_id\": \"00000000-0000-4000-8000-000000001001\", \"event_id\": \"00000000-0000-4000-8000-000000001000\", \"bank_id\": \"bank-a\", \"url\": \"http://127.0.0.1:9/hook\", \"secret\": \"s3\", \"event_type\": \"consolidation.completed\", \"payload\": \"{\\\"event_id\\\":\\\"00000000-0000-4000-8000-000000001000\\\",\\\"event\\\":\\\"consolidation.completed\\\",\\\"bank_id\\\":\\\"bank-a\\\",\\\"operation_id\\\":\\\"00000000-0000-4000-8000-000000000001\\\",\\\"status\\\":\\\"completed\\\",\\\"timestamp\\\":\\\"2026-03-14T12:00:00Z\\\",\\\"data\\\":{\\\"observations_created\\\":1,\\\"observations_updated\\\":2,\\\"observations_deleted\\\":0}}\", \"webhook_id\": \"00000000-0000-4000-8000-000000000002\", \"http_config\": {\"method\": \"POST\", \"timeout_seconds\": 30, \"headers\": {}, \"params\": {}}}", {"datetime": "2026-03-14T12:00:00+00:00"}]

            INSERT INTO "public".async_operations
              (operation_id, bank_id, operation_type, status, task_payload, result_metadata, created_at, updated_at)
            VALUES ($1, $2, 'webhook_delivery', 'pending', $3::jsonb, '{}'::jsonb, $4, $4)
            
