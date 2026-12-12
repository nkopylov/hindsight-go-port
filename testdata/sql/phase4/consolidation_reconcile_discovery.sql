-- golden: consolidation_reconcile_discovery
-- source: hindsight_api/engine/maintenance.py:MaintenanceLoop._run_reconcile
-- statement 1 fetch []
SELECT schema_name, bank_id FROM "public".banks_needing_consolidation()
