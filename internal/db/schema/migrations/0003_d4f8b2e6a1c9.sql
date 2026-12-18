ALTER TABLE {{.Schema}}.memory_units ADD COLUMN IF NOT EXISTS consolidation_outage_failures INTEGER, ADD COLUMN IF NOT EXISTS consolidation_outage_at TIMESTAMP WITH TIME ZONE;

ALTER TABLE {{.Schema}}.invalidated_memory_units ADD COLUMN IF NOT EXISTS consolidation_outage_failures INTEGER, ADD COLUMN IF NOT EXISTS consolidation_outage_at TIMESTAMP WITH TIME ZONE;
