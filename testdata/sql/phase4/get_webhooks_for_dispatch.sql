-- golden: get_webhooks_for_dispatch
-- source: hindsight_api/engine/db/ops_postgresql.py:PostgreSQLOps.get_webhooks_for_dispatch
-- statement 1 fetch ["bank-a"]

            SELECT id, bank_id, url, secret, event_types, enabled, http_config::text
            FROM webhooks
            WHERE (bank_id = $1 OR bank_id IS NULL) AND enabled = true
            
