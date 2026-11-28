ALTER TABLE automation_deadline_occurrences
    ADD COLUMN node_id text NOT NULL DEFAULT '',
    ADD COLUMN node_attempt integer NOT NULL DEFAULT 0,
    ADD CONSTRAINT automation_deadline_occurrence_node_check CHECK (
        (node_id = '' AND node_attempt = 0) OR (node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$' AND node_attempt > 0)
    ),
    DROP CONSTRAINT automation_deadline_occurrences_pkey,
    ADD PRIMARY KEY (tenant_id, project_id, rule_id, rule_revision, record_id, source_date, node_id, node_attempt);

ALTER TABLE automation_runs
    ADD COLUMN source_node_id text,
    ADD COLUMN source_node_attempt integer,
    ADD CONSTRAINT automation_runs_source_node_check CHECK (
        (source_node_id IS NULL AND source_node_attempt IS NULL)
        OR (scheduled_for IS NOT NULL
            AND source_node_id IS NOT NULL AND source_node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
            AND source_node_attempt IS NOT NULL AND source_node_attempt > 0)
    );

CREATE TABLE automation_record_node_dates (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    plan_revision bigint NOT NULL,
    flow_config_revision bigint NOT NULL CHECK (flow_config_revision > 0),
    flow_key text NOT NULL CHECK (flow_key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    node_id text NOT NULL CHECK (node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    start_date date,
    due_date date,
    PRIMARY KEY (tenant_id, project_id, record_id, node_id),
    FOREIGN KEY (tenant_id, project_id, record_id, plan_revision)
        REFERENCES record_plan_revisions (tenant_id, project_id, record_id, revision) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE,
    CHECK (start_date IS NOT NULL OR due_date IS NOT NULL),
    CHECK (start_date IS NULL OR due_date IS NULL OR start_date <= due_date)
);

CREATE FUNCTION automation_extract_node_plan_dates(node_schedules jsonb)
RETURNS TABLE (node_id text, start_date date, due_date date)
LANGUAGE sql STABLE STRICT
BEGIN ATOMIC
    WITH latest_node AS (
        -- Match the plan reader's last-entry-wins behavior before validating dates.
        SELECT DISTINCT ON (entry.node->>'nodeId') entry.node->>'nodeId' AS node_id, entry.node->'schedule' AS schedule
        FROM jsonb_array_elements(node_schedules) WITH ORDINALITY AS entry(node, position)
        WHERE jsonb_typeof(entry.node->'nodeId') = 'string'
            AND (entry.node->>'nodeId') COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
        ORDER BY entry.node->>'nodeId', entry.position DESC
    )
    SELECT latest.node_id, dates.start_date, dates.due_date
    FROM latest_node latest
    CROSS JOIN LATERAL (
        SELECT max(value_date) FILTER (WHERE field_id = 'startDate') AS start_date,
            max(value_date) FILTER (WHERE field_id = 'dueDate') AS due_date
        FROM automation_extract_iso_date_attributes(
            CASE WHEN jsonb_typeof(latest.schedule) = 'object' THEN latest.schedule END
        )
    ) dates
    WHERE jsonb_typeof(latest.schedule) = 'object'
        AND (NOT (latest.schedule ? 'startDate') OR latest.schedule->'startDate' = '""'::jsonb OR dates.start_date IS NOT NULL)
        AND (NOT (latest.schedule ? 'dueDate') OR latest.schedule->'dueDate' = '""'::jsonb OR dates.due_date IS NOT NULL)
        AND (dates.start_date IS NOT NULL OR dates.due_date IS NOT NULL)
        AND (dates.start_date IS NULL OR dates.due_date IS NULL OR dates.start_date <= dates.due_date);
END;

CREATE FUNCTION sync_automation_record_node_dates()
RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    projection text := format('%I.automation_record_node_dates', TG_TABLE_SCHEMA);
    newer_plan_exists boolean;
BEGIN
    -- Normal plan writes hold the project lock. The record lock also orders
    -- projection refreshes for direct inserts in the same record.
    EXECUTE format('SELECT 1 FROM %I.records WHERE (tenant_id, project_id, id) = ($1, $2, $3) FOR NO KEY UPDATE', TG_TABLE_SCHEMA)
        USING NEW.tenant_id, NEW.project_id, NEW.record_id;
    EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I.record_plan_revisions
        WHERE (tenant_id, project_id, record_id) = ($1, $2, $3) AND revision > $4)', TG_TABLE_SCHEMA)
        INTO newer_plan_exists USING NEW.tenant_id, NEW.project_id, NEW.record_id, NEW.revision;
    IF newer_plan_exists THEN
        RETURN NEW;
    END IF;

    EXECUTE 'DELETE FROM ' || projection || ' WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)'
        USING NEW.tenant_id, NEW.project_id, NEW.record_id;
    IF NEW.flow_config_revision > 0 AND NEW.flow_key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$' THEN
        EXECUTE format('INSERT INTO %s
            (tenant_id, project_id, record_id, plan_revision, flow_config_revision, flow_key, node_id, start_date, due_date)
            SELECT $1, $2, $3, $4, $5, $6, dates.node_id, dates.start_date, dates.due_date
            FROM %I.automation_extract_node_plan_dates($7) dates', projection, TG_TABLE_SCHEMA)
            USING NEW.tenant_id, NEW.project_id, NEW.record_id, NEW.revision, NEW.flow_config_revision, NEW.flow_key, NEW.node_schedules;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER record_plan_revisions_sync_automation_node_dates
    AFTER INSERT ON record_plan_revisions
    FOR EACH ROW EXECUTE FUNCTION sync_automation_record_node_dates();

INSERT INTO automation_record_node_dates
    (tenant_id, project_id, record_id, plan_revision, flow_config_revision, flow_key, node_id, start_date, due_date)
SELECT latest.tenant_id, latest.project_id, latest.record_id, latest.revision, latest.flow_config_revision,
    latest.flow_key, dates.node_id, dates.start_date, dates.due_date
FROM (
    SELECT DISTINCT ON (tenant_id, project_id, record_id)
        tenant_id, project_id, record_id, revision, flow_config_revision, flow_key, node_schedules
    FROM record_plan_revisions
    ORDER BY tenant_id, project_id, record_id, revision DESC
) latest
CROSS JOIN LATERAL automation_extract_node_plan_dates(latest.node_schedules) dates
WHERE latest.flow_config_revision > 0 AND latest.flow_key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$';

CREATE INDEX automation_record_node_dates_by_start
    ON automation_record_node_dates (tenant_id, project_id, flow_key, start_date, record_id, node_id)
    WHERE start_date IS NOT NULL;
CREATE INDEX automation_record_node_dates_by_due
    ON automation_record_node_dates (tenant_id, project_id, flow_key, due_date, record_id, node_id)
    WHERE due_date IS NOT NULL;
