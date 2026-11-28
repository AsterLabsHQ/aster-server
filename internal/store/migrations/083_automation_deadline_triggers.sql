ALTER TABLE automation_rule_revisions
    DROP CONSTRAINT automation_rule_revisions_trigger_event_type_check,
    ADD CONSTRAINT automation_rule_revisions_trigger_event_type_check
        CHECK (trigger_event_type IN ('work_item.created', 'work_item.updated', 'work_item.status_changed',
            'work_item.node_completed', 'work_item.date_reached'));

ALTER TABLE automation_runs
    ALTER COLUMN trigger_event_id DROP NOT NULL,
    ADD COLUMN scheduled_for timestamptz,
    ADD CONSTRAINT automation_runs_trigger_origin_check
        CHECK ((trigger_event_id IS NULL) <> (scheduled_for IS NULL));

CREATE TABLE automation_deadline_occurrences (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    rule_revision bigint NOT NULL,
    record_id text NOT NULL,
    source_date date NOT NULL,
    record_system_id uuid,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, rule_id, rule_revision, record_id, source_date),
    FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision),
    FOREIGN KEY (tenant_id, project_id, record_id)
        REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id)
);

CREATE TABLE automation_record_date_values (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    type_id text NOT NULL,
    record_id text NOT NULL,
    field_id text NOT NULL CHECK (field_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    value_date date NOT NULL,
    record_system_id uuid,
    PRIMARY KEY (tenant_id, project_id, record_id, field_id),
    FOREIGN KEY (tenant_id, project_id, type_id, record_id)
        REFERENCES records (tenant_id, project_id, type_id, id) ON UPDATE CASCADE ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id) ON DELETE CASCADE
);

CREATE FUNCTION automation_extract_iso_date_attributes(attributes jsonb)
RETURNS TABLE (field_id text, value_date date)
LANGUAGE sql STABLE STRICT SET search_path = pg_catalog
AS $$
    SELECT parsed.key, parsed.value_date
    FROM (
        SELECT entry.key, CASE
            WHEN jsonb_typeof(entry.value) = 'string'
                AND (entry.value #>> '{}') COLLATE "C" ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
                AND pg_input_is_valid(entry.value #>> '{}', 'pg_catalog.date')
            THEN (entry.value #>> '{}')::date
        END AS value_date
        FROM jsonb_each(attributes) entry
        WHERE entry.key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
    ) parsed
    WHERE parsed.value_date IS NOT NULL;
$$;

CREATE FUNCTION sync_automation_record_date_values()
RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    projection text := format('%I.automation_record_date_values', TG_TABLE_SCHEMA);
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF (OLD.attributes, OLD.type_id, OLD.archived_at IS NULL)
            IS NOT DISTINCT FROM (NEW.attributes, NEW.type_id, NEW.archived_at IS NULL) THEN
            IF OLD.system_id IS DISTINCT FROM NEW.system_id THEN
                EXECUTE 'UPDATE ' || projection || '
                    SET record_system_id = $4 WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)'
                    USING NEW.tenant_id, NEW.project_id, NEW.id, NEW.system_id;
            END IF;
            RETURN NEW;
        END IF;
        EXECUTE 'DELETE FROM ' || projection || ' WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)'
            USING NEW.tenant_id, NEW.project_id, NEW.id;
    END IF;
    IF NEW.archived_at IS NULL AND NEW.attributes <> '{}'::jsonb THEN
        EXECUTE format('INSERT INTO %s (tenant_id, project_id, type_id, record_id, field_id, value_date, record_system_id)
            SELECT $1, $2, $3, $4, dates.field_id, dates.value_date, $5
            FROM %I.automation_extract_iso_date_attributes($6) dates', projection, TG_TABLE_SCHEMA)
            USING NEW.tenant_id, NEW.project_id, NEW.type_id, NEW.id, NEW.system_id, NEW.attributes;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER records_sync_automation_date_values
    AFTER INSERT OR UPDATE OF attributes, type_id, archived_at, system_id ON records
    FOR EACH ROW EXECUTE FUNCTION sync_automation_record_date_values();

INSERT INTO automation_record_date_values (tenant_id, project_id, type_id, record_id, field_id, value_date, record_system_id)
SELECT item.tenant_id, item.project_id, item.type_id, item.id, dates.field_id, dates.value_date, item.system_id
FROM records item
CROSS JOIN LATERAL automation_extract_iso_date_attributes(item.attributes) dates
WHERE item.archived_at IS NULL;

CREATE INDEX automation_record_date_values_due
    ON automation_record_date_values (tenant_id, project_id, type_id, field_id, value_date, record_id);

CREATE INDEX records_automation_planned_due
    ON records (tenant_id, project_id, type_id, planned_due_date, id)
    WHERE archived_at IS NULL AND planned_due_date IS NOT NULL;
