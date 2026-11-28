ALTER TABLE automation_rule_revisions
    ADD COLUMN collection_generation bigint,
    ADD COLUMN collection_active_since timestamptz,
    DROP CONSTRAINT automation_rule_revisions_trigger_event_type_check,
    ADD CONSTRAINT automation_rule_revisions_trigger_event_type_check
        CHECK (trigger_event_type IN ('work_item.created', 'work_item.updated', 'work_item.status_changed',
            'work_item.node_completed', 'work_item.date_reached', 'work_item.dwell_elapsed', 'automation.collection_scheduled')),
    ADD CONSTRAINT automation_rule_revisions_collection_generation_fk
        FOREIGN KEY (tenant_id, project_id, rule_id, collection_generation)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision),
    ADD CONSTRAINT automation_rule_revisions_collection_revision_key
        UNIQUE (tenant_id, project_id, rule_id, revision, collection_generation),
    ADD CONSTRAINT automation_rule_revisions_collection_check CHECK (
        (trigger_event_type <> 'automation.collection_scheduled'
            AND trigger->'collection' IS NULL AND collection_generation IS NULL AND collection_active_since IS NULL)
        OR (trigger_event_type = 'automation.collection_scheduled'
            AND (jsonb_typeof(trigger->'collection') = 'object') IS TRUE
            AND collection_generation IS NOT NULL AND collection_generation BETWEEN 1 AND revision
            AND ((collection_active_since IS NULL AND NOT enabled)
                OR (collection_active_since IS NOT NULL AND isfinite(collection_active_since))))
    );

ALTER TABLE records ADD COLUMN collection_position bigint GENERATED ALWAYS AS IDENTITY
    CHECK (collection_position > 0);

CREATE UNIQUE INDEX records_collection_position
    ON records (tenant_id, project_id, type_id, collection_position);

CREATE FUNCTION reject_record_collection_position_change()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'record collection position is immutable' USING ERRCODE = '23514';
END;
$$;

CREATE TRIGGER records_immutable_collection_position
    BEFORE UPDATE OF collection_position ON records
    FOR EACH ROW WHEN (OLD.collection_position IS DISTINCT FROM NEW.collection_position)
    EXECUTE FUNCTION reject_record_collection_position_change();

CREATE TABLE automation_collection_batches (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL DEFAULT gen_random_uuid(),
    rule_id text NOT NULL,
    generation bigint NOT NULL,
    rule_revision bigint NOT NULL,
    occurrence_date date NOT NULL,
    scheduled_for timestamptz NOT NULL,
    enrollment_cutoff bigint NOT NULL CHECK (enrollment_cutoff >= 0),
    cursor_position bigint NOT NULL DEFAULT 0 CHECK (cursor_position >= 0 AND cursor_position <= enrollment_cutoff),
    matched_count integer NOT NULL DEFAULT 0 CHECK (matched_count >= 0),
    succeeded_count integer NOT NULL DEFAULT 0 CHECK (succeeded_count >= 0),
    failed_count integer NOT NULL DEFAULT 0 CHECK (failed_count >= 0),
    skipped_count integer NOT NULL DEFAULT 0 CHECK (skipped_count >= 0),
    status text NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'completed', 'canceled')),
    started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    finished_at timestamptz,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, rule_id, generation, occurrence_date),
    UNIQUE (tenant_id, project_id, rule_id, rule_revision, id),
    CHECK ((status = 'running') = (finished_at IS NULL)),
    CHECK (matched_count = succeeded_count + failed_count + skipped_count),
    CHECK (isfinite(occurrence_date) AND isfinite(scheduled_for)),
    FOREIGN KEY (tenant_id, project_id, rule_id, generation)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision),
    FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision, generation)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision, collection_generation)
);

CREATE INDEX automation_collection_batches_open
    ON automation_collection_batches (tenant_id, project_id, scheduled_for, id)
    WHERE status = 'running';
CREATE UNIQUE INDEX automation_collection_batches_one_open_per_rule
    ON automation_collection_batches (tenant_id, project_id, rule_id)
    WHERE status = 'running';
CREATE INDEX automation_collection_batches_by_rule
    ON automation_collection_batches (tenant_id, project_id, rule_id, occurrence_date DESC, id DESC);

ALTER TABLE automation_runs
    ADD COLUMN collection_batch_id uuid,
    ADD CONSTRAINT automation_runs_collection_batch_scope_fk
        FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision, collection_batch_id)
        REFERENCES automation_collection_batches (tenant_id, project_id, rule_id, rule_revision, id),
    ADD CONSTRAINT automation_runs_collection_origin_check CHECK (
        collection_batch_id IS NULL OR (scheduled_for IS NOT NULL AND source_node_id IS NULL AND source_entered_at IS NULL)
    );

CREATE UNIQUE INDEX automation_runs_collection_batch_source
    ON automation_runs (tenant_id, project_id, collection_batch_id, source_record_id)
    WHERE collection_batch_id IS NOT NULL;
