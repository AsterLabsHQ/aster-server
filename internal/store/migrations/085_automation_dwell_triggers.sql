ALTER TABLE automation_rule_revisions
    DROP CONSTRAINT automation_rule_revisions_trigger_event_type_check,
    ADD CONSTRAINT automation_rule_revisions_trigger_event_type_check
        CHECK (trigger_event_type IN ('work_item.created', 'work_item.updated', 'work_item.status_changed',
            'work_item.node_completed', 'work_item.date_reached', 'work_item.dwell_elapsed'));

ALTER TABLE records
    ADD COLUMN status_entered_at timestamptz,
    ADD COLUMN status_entered_revision bigint,
    ADD CONSTRAINT records_status_entered_pair_check CHECK (
        (status_entered_at IS NULL) = (status_entered_revision IS NULL)
        AND (status_entered_revision IS NULL OR status_entered_revision BETWEEN 1 AND revision)
    );

-- Pick the newest evidence first. An inconsistent revision or status must not
-- make an old transition look current.
WITH proven_entry AS (
    SELECT item.tenant_id, item.project_id, item.id,
        COALESCE(latest.occurred_at, item.created_at) AS entered_at,
        COALESCE(latest.resource_revision, 1) AS entry_revision
    FROM records item
    LEFT JOIN LATERAL (
        SELECT audit.id, audit.event_type, audit.resource_revision, audit.occurred_at, audit.details
        FROM audit_events audit
        WHERE (audit.tenant_id, audit.project_id, audit.resource_type, audit.resource_id) =
            (item.tenant_id, item.project_id, 'work_item', item.id)
          AND audit.event_type IN ('work_item.created', 'work_item.status_changed', 'work_item.workflow_migrated')
        ORDER BY audit.resource_revision DESC NULLS FIRST, audit.occurred_at DESC, audit.id DESC LIMIT 1
    ) latest ON true
    LEFT JOIN LATERAL (
        SELECT history.id, history.record_revision, history.type_id, history.target_config_revision,
            history.target_workflow_id, history.target_status_id
        FROM record_workflow_migrations history
        WHERE (history.tenant_id, history.project_id, history.record_id) = (item.tenant_id, item.project_id, item.id)
        ORDER BY history.record_revision DESC LIMIT 1
    ) migration ON true
    LEFT JOIN project_config_revisions config
        ON latest.event_type = 'work_item.created' AND item.flow_key IS NULL
        AND (config.tenant_id, config.project_id, config.revision) = (item.tenant_id, item.project_id, item.config_revision)
    LEFT JOIN LATERAL (
        SELECT kind->'workflow' AS workflow
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(config.snapshot->'types') = 'array'
            THEN config.snapshot->'types' ELSE '[]'::jsonb END) kind
        WHERE kind->>'id' = item.type_id LIMIT 1
    ) legacy ON true
    LEFT JOIN project_record_flows pinned
        ON latest.event_type = 'work_item.created'
        AND (pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
            (item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key)
    WHERE (latest.id IS NULL AND migration.id IS NULL AND item.revision = 1 AND item.flow_revision_override IS NULL
            AND isfinite(item.created_at))
       OR (latest.resource_revision BETWEEN 1 AND item.revision
            AND isfinite(latest.occurred_at) AND latest.occurred_at >= item.created_at
            AND CASE latest.event_type
                WHEN 'work_item.created' THEN
                    latest.resource_revision = 1 AND migration.id IS NULL AND item.flow_revision_override IS NULL
                    AND latest.details->'typeId' = to_jsonb(item.type_id)
                    AND ((item.flow_key IS NULL AND latest.details->>'workflowId' IS NULL)
                        OR latest.details->'workflowId' = to_jsonb(item.flow_key))
                    AND item.status = CASE WHEN item.flow_key IS NOT NULL THEN pinned.snapshot->>'initialStatusId'
                        WHEN legacy.workflow IS NULL OR legacy.workflow = 'null'::jsonb THEN 'todo'
                        ELSE legacy.workflow->>'initialStatusId' END
                WHEN 'work_item.status_changed' THEN
                    latest.resource_revision > 1 AND latest.details->'status' = to_jsonb(item.status)
                    AND jsonb_typeof(latest.details->'previousStatus') = 'string'
                    AND latest.details->>'previousStatus' <> item.status
                    AND ((migration.id IS NULL AND item.flow_revision_override IS NULL)
                        OR (migration.record_revision < latest.resource_revision
                            AND (migration.type_id, migration.target_config_revision, migration.target_workflow_id) =
                                (item.type_id, item.flow_config_revision, item.flow_key)))
                WHEN 'work_item.workflow_migrated' THEN
                    latest.details->'status' = to_jsonb(item.status)
                    AND latest.details->'migrationId' = to_jsonb(migration.id)
                    AND (migration.record_revision, migration.type_id, migration.target_config_revision,
                        migration.target_workflow_id, migration.target_status_id) =
                        (latest.resource_revision, item.type_id, item.flow_config_revision, item.flow_key, item.status)
                ELSE false END)
)
UPDATE records item SET status_entered_at = proven.entered_at, status_entered_revision = proven.entry_revision
FROM proven_entry proven
WHERE (item.tenant_id, item.project_id, item.id) = (proven.tenant_id, proven.project_id, proven.id);

CREATE FUNCTION sync_record_status_dwell_clock()
RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.status_entered_at := NEW.created_at;
        NEW.status_entered_revision := NEW.revision;
    -- BEFORE triggers use the pin inputs because flow_config_revision is generated after them.
    ELSIF (OLD.status, OLD.type_id, OLD.flow_key, COALESCE(OLD.flow_revision_override, OLD.config_revision))
        IS DISTINCT FROM
        (NEW.status, NEW.type_id, NEW.flow_key, COALESCE(NEW.flow_revision_override, NEW.config_revision)) THEN
        NEW.status_entered_at := clock_timestamp();
        NEW.status_entered_revision := NEW.revision;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER records_sync_status_dwell_clock
    BEFORE INSERT OR UPDATE OF status, type_id, flow_key, flow_revision_override, config_revision ON records
    FOR EACH ROW EXECUTE FUNCTION sync_record_status_dwell_clock();

CREATE INDEX records_automation_status_dwell
    ON records (tenant_id, project_id, type_id, status, status_entered_at, id)
    WHERE archived_at IS NULL AND status_entered_at IS NOT NULL;

ALTER TABLE record_node_attempts ADD COLUMN dwell_opened_at timestamptz;

CREATE FUNCTION automation_active_node_dwell_opened_at(snapshot jsonb)
RETURNS timestamptz LANGUAGE sql STABLE STRICT SET search_path = pg_catalog AS $$
    SELECT CASE WHEN snapshot->>'state' = 'active' AND snapshot->>'invalidatedAt' IS NULL
        AND jsonb_typeof(snapshot->'openedAt') = 'string'
        AND (snapshot->>'openedAt') COLLATE "C" ~
            '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$'
        AND pg_input_is_valid(snapshot->>'openedAt', 'pg_catalog.timestamptz')
        THEN (snapshot->>'openedAt')::timestamptz END;
$$;

UPDATE record_node_attempts
SET dwell_opened_at = automation_active_node_dwell_opened_at(snapshot)
WHERE snapshot->>'state' = 'active' AND snapshot->>'invalidatedAt' IS NULL;

CREATE FUNCTION sync_record_node_dwell_clock()
RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    EXECUTE format('SELECT %I.automation_active_node_dwell_opened_at($1)', TG_TABLE_SCHEMA)
        INTO NEW.dwell_opened_at USING NEW.snapshot;
    RETURN NEW;
END;
$$;

CREATE TRIGGER record_node_attempts_sync_dwell_clock
    BEFORE INSERT OR UPDATE OF snapshot ON record_node_attempts
    FOR EACH ROW EXECUTE FUNCTION sync_record_node_dwell_clock();

CREATE INDEX record_node_attempts_automation_dwell
    ON record_node_attempts (tenant_id, project_id, dwell_opened_at, record_id, node_id, attempt)
    WHERE dwell_opened_at IS NOT NULL;

CREATE TABLE automation_dwell_occurrences (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    rule_revision bigint NOT NULL,
    record_id text NOT NULL,
    node_id text NOT NULL DEFAULT '',
    entry_revision bigint NOT NULL CHECK (entry_revision > 0),
    record_system_id uuid,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, rule_id, rule_revision, record_id, node_id, entry_revision),
    CHECK (node_id = '' OR (node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$' AND entry_revision <= 2147483647)),
    FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id)
);

ALTER TABLE automation_runs
    ADD COLUMN source_status_id text,
    ADD COLUMN source_entered_at timestamptz,
    ADD CONSTRAINT automation_runs_dwell_source_check CHECK (
        (source_entered_at IS NULL AND source_status_id IS NULL)
        OR (source_entered_at IS NOT NULL AND isfinite(source_entered_at)
            AND scheduled_for IS NOT NULL AND scheduled_for > source_entered_at
            AND ((source_status_id IS NOT NULL AND source_status_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'
                    AND source_node_id IS NULL)
                OR (source_status_id IS NULL AND source_node_id IS NOT NULL)))
    );
