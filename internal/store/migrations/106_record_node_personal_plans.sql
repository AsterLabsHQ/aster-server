CREATE TABLE record_node_personal_plan_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    record_system_id uuid NOT NULL,
    type_id text NOT NULL,
    flow_config_revision bigint NOT NULL,
    flow_key text NOT NULL,
    workflow_epoch bigint NOT NULL CHECK (workflow_epoch >= 0),
    node_id text NOT NULL CHECK (node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    record_revision bigint NOT NULL CHECK (record_revision > 0),
    actor_member_id text NOT NULL,
    mode text NOT NULL CHECK (mode IN ('node_total', 'per_person')),
    change_kind text NOT NULL CHECK (change_kind IN ('mode', 'schedule')),
    start_date date CHECK (start_date BETWEEN DATE '0001-01-01' AND DATE '9999-12-31'),
    due_date date CHECK (due_date BETWEEN DATE '0001-01-01' AND DATE '9999-12-31'),
    estimate_minutes integer CHECK (estimate_minutes BETWEEN 0 AND 525600),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, project_id, record_system_id, flow_config_revision, flow_key, workflow_epoch, node_id, revision),
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    FOREIGN KEY (tenant_id, project_id, flow_config_revision, type_id, flow_key)
        REFERENCES project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id),
    CHECK (workflow_epoch = 0 OR workflow_epoch <= record_revision),
    CHECK (start_date IS NULL OR due_date IS NULL OR start_date <= due_date),
    CHECK (change_kind <> 'mode' OR (start_date IS NULL AND due_date IS NULL AND estimate_minutes IS NULL)),
    CHECK (change_kind <> 'schedule' OR mode = 'per_person')
);

CREATE INDEX record_node_personal_plan_member_history ON record_node_personal_plan_revisions (
    tenant_id, project_id, record_system_id, flow_config_revision, flow_key, workflow_epoch, node_id, actor_member_id, revision DESC
) WHERE change_kind = 'schedule';
