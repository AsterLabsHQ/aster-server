CREATE TABLE record_plan_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    record_revision bigint NOT NULL CHECK (record_revision > 0),
    flow_config_revision bigint,
    flow_key text,
    node_schedules jsonb NOT NULL CHECK (jsonb_typeof(node_schedules) = 'array'),
    milestones jsonb NOT NULL CHECK (jsonb_typeof(milestones) = 'array'),
    PRIMARY KEY (tenant_id, project_id, record_id, revision),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id) ON DELETE CASCADE,
    CHECK ((flow_config_revision IS NULL) = (flow_key IS NULL))
);
