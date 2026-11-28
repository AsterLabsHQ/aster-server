ALTER TABLE automation_rule_revisions
    ADD COLUMN recurrence_generation bigint,
    ADD COLUMN recurrence_started_at timestamptz,
    ADD COLUMN recurrence_active_since timestamptz,
    ADD CONSTRAINT automation_rule_revisions_recurrence_generation_fk
        FOREIGN KEY (tenant_id, project_id, rule_id, recurrence_generation)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision),
    ADD CONSTRAINT automation_rule_revisions_recurrence_check CHECK (
        (recurrence_started_at IS NULL) = (recurrence_active_since IS NULL)
        AND ((recurrence_generation IS NULL AND recurrence_started_at IS NULL
                AND trigger #> '{deadline,recurrence}' IS NULL)
            OR (recurrence_generation IS NOT NULL AND recurrence_generation BETWEEN 1 AND revision
                AND trigger_event_type = 'work_item.date_reached'
                AND (jsonb_typeof(trigger #> '{deadline,recurrence}') = 'object') IS TRUE
                AND ((recurrence_started_at IS NULL AND NOT enabled)
                    OR (recurrence_started_at IS NOT NULL AND isfinite(recurrence_started_at)
                        AND isfinite(recurrence_active_since) AND recurrence_active_since >= recurrence_started_at))))
    );

CREATE TABLE automation_deadline_series (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    generation bigint NOT NULL,
    record_id text NOT NULL,
    node_id text NOT NULL DEFAULT '',
    node_attempt integer NOT NULL DEFAULT 0,
    source_date date NOT NULL,
    next_local_date date,
    record_system_id uuid,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, rule_id, generation, record_id, node_id, node_attempt, source_date),
    CHECK ((node_id = '' AND node_attempt = 0) OR (node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$' AND node_attempt > 0)),
    FOREIGN KEY (tenant_id, project_id, rule_id, generation)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id)
);

CREATE INDEX automation_deadline_series_next
    ON automation_deadline_series (tenant_id, project_id, rule_id, generation, next_local_date)
    WHERE next_local_date IS NOT NULL;

ALTER TABLE automation_runs
    ADD COLUMN occurrence_date date,
    ADD COLUMN date_phase text,
    ADD CONSTRAINT automation_runs_date_occurrence_check CHECK (
        (occurrence_date IS NULL AND date_phase IS NULL)
        OR (occurrence_date IS NOT NULL AND date_phase IS NOT NULL AND date_phase IN ('early', 'due', 'late')
            AND scheduled_for IS NOT NULL AND source_entered_at IS NULL)
    );
