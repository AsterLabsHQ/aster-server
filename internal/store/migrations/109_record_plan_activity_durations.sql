CREATE TABLE record_plan_activity_durations (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    record_system_id uuid NOT NULL,
    node_id text NOT NULL DEFAULT '' CHECK (node_id = '' OR node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    flow_config_revision bigint NOT NULL,
    flow_key text NOT NULL,
    workflow_epoch bigint NOT NULL CHECK (workflow_epoch >= 0),
    workdays integer NOT NULL CHECK (workdays BETWEEN 1 AND 366),
    PRIMARY KEY (tenant_id, project_id, record_id, node_id, flow_config_revision, flow_key, workflow_epoch),
    CHECK (CASE WHEN node_id = '' THEN flow_config_revision = 0 AND flow_key = '' AND workflow_epoch = 0
        ELSE flow_config_revision > 0 AND flow_key <> '' END),
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id) ON DELETE CASCADE
);
