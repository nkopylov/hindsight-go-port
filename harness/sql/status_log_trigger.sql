-- Status transition journal (07 §6, §12); harness databases only. Idempotent: re-run when new schemas
-- appear. The only object outside schema harness is trigger harness_status_log (dumps drop harness_*).
CREATE SCHEMA IF NOT EXISTS harness;

CREATE TABLE IF NOT EXISTS harness._status_log (
    seq          bigserial PRIMARY KEY,
    schema_name  text    NOT NULL,
    operation_id uuid    NOT NULL,
    bank_id      text    NOT NULL,
    old_status   text    NOT NULL,
    new_status   text,             -- NULL: the row was deleted
    payload_null boolean NOT NULL, -- task_payload IS NULL (batch parents, restored records)
    bank_gone    boolean NOT NULL  -- delete cascaded from the bank row
);

CREATE OR REPLACE FUNCTION harness.status_log() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    gone boolean := false;
BEGIN
    IF TG_OP = 'DELETE' THEN
        EXECUTE format('SELECT NOT EXISTS (SELECT 1 FROM %I.banks WHERE bank_id = $1)', TG_TABLE_SCHEMA)
            INTO gone USING OLD.bank_id;
        INSERT INTO harness._status_log (schema_name, operation_id, bank_id, old_status, new_status, payload_null, bank_gone)
        VALUES (TG_TABLE_SCHEMA, OLD.operation_id, OLD.bank_id, OLD.status, NULL, OLD.task_payload IS NULL, gone);
        RETURN OLD;
    END IF;
    INSERT INTO harness._status_log (schema_name, operation_id, bank_id, old_status, new_status, payload_null, bank_gone)
    VALUES (TG_TABLE_SCHEMA, NEW.operation_id, NEW.bank_id, OLD.status, NEW.status, NEW.task_payload IS NULL, false);
    RETURN NEW;
END
$$;

DO $$
DECLARE
    s text;
BEGIN
    FOR s IN
        SELECT n.nspname
        FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE c.relname = 'async_operations' AND c.relkind IN ('r', 'p') AND n.nspname <> 'harness'
        ORDER BY n.nspname
    LOOP
        EXECUTE format('CREATE OR REPLACE TRIGGER harness_status_log AFTER UPDATE OF status OR DELETE '
                       'ON %I.async_operations FOR EACH ROW EXECUTE FUNCTION harness.status_log()', s);
    END LOOP;
END
$$;
