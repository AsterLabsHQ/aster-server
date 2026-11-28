CREATE TABLE automation_rules (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL CHECK (char_length(id) BETWEEN 1 AND 128),
    current_revision bigint NOT NULL CHECK (current_revision > 0),
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id)
);

CREATE TABLE automation_rule_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    name text NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    installation_id text NOT NULL,
    authorization_id bigint NOT NULL CHECK (authorization_id > 0),
    enabled boolean NOT NULL,
    trigger jsonb NOT NULL CHECK (jsonb_typeof(trigger) = 'object'),
    trigger_event_type text GENERATED ALWAYS AS (trigger->>'eventType') STORED NOT NULL
        CHECK (trigger_event_type IN ('work_item.created', 'work_item.updated', 'work_item.status_changed', 'work_item.node_completed')),
    conditions jsonb NOT NULL CHECK (jsonb_typeof(conditions) = 'array'),
    action jsonb NOT NULL CHECK (jsonb_typeof(action) = 'object'),
    start_position bigint NOT NULL CHECK (start_position >= 0),
    created_by_member_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, rule_id, revision),
    FOREIGN KEY (tenant_id, project_id, rule_id) REFERENCES automation_rules (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, installation_id) REFERENCES application_installations (tenant_id, id),
    FOREIGN KEY (tenant_id, created_by_member_id) REFERENCES tenant_members (tenant_id, id)
);

ALTER TABLE automation_rules ADD FOREIGN KEY (tenant_id, project_id, id, current_revision)
    REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE automation_rule_progress (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    rule_id text NOT NULL,
    rule_revision bigint NOT NULL,
    last_position bigint NOT NULL CHECK (last_position >= 0),
    PRIMARY KEY (tenant_id, project_id, rule_id, rule_revision),
    FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision)
);

CREATE TABLE automation_runs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    rule_id text NOT NULL,
    rule_revision bigint NOT NULL,
    trigger_event_id text NOT NULL,
    trigger_position bigint NOT NULL CHECK (trigger_position > 0),
    status text NOT NULL CHECK (status IN ('succeeded', 'skipped', 'failed')),
    reason_code text CHECK (reason_code ~ '^[a-z][a-z0-9_]{0,79}$'),
    source_record_id text NOT NULL,
    result_record_id text,
    processed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, rule_id, rule_revision, trigger_event_id),
    FOREIGN KEY (tenant_id, project_id, rule_id, rule_revision)
        REFERENCES automation_rule_revisions (tenant_id, project_id, rule_id, revision),
    FOREIGN KEY (tenant_id, project_id, trigger_event_id) REFERENCES audit_events (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, source_record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, result_record_id) REFERENCES records (tenant_id, project_id, id)
);

CREATE INDEX automation_runs_by_rule ON automation_runs (tenant_id, project_id, rule_id, trigger_position DESC, id DESC);

ALTER TABLE audit_events ADD COLUMN actor_automation_run_id text,
    ADD CHECK (actor_automation_run_id IS NULL OR actor_application_id IS NOT NULL),
    ADD FOREIGN KEY (tenant_id, project_id, actor_automation_run_id)
        REFERENCES automation_runs (tenant_id, project_id, id);

CREATE INDEX event_outbox_by_automation_trigger ON event_outbox (tenant_id, project_id, event_type, position)
    WHERE customer_visible;
