CREATE TABLE record_node_assignees (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    record_system_id uuid NOT NULL,
    type_id text NOT NULL,
    flow_config_revision bigint NOT NULL,
    flow_key text NOT NULL,
    node_id text NOT NULL CHECK (node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, record_system_id, flow_config_revision, flow_key, node_id, member_id),
    FOREIGN KEY (tenant_id, project_id, record_id, record_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    FOREIGN KEY (tenant_id, project_id, flow_config_revision, type_id, flow_key)
        REFERENCES project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key),
    FOREIGN KEY (tenant_id, project_id, member_id)
        REFERENCES project_members (tenant_id, project_id, member_id) ON DELETE CASCADE
);

CREATE INDEX record_node_assignees_by_member
    ON record_node_assignees (tenant_id, member_id, project_id, record_id);
CREATE INDEX record_node_assignees_by_record
    ON record_node_assignees (tenant_id, project_id, record_id);

CREATE INDEX record_role_assignments_member_work
    ON record_role_assignments (tenant_id, member_id, project_id, record_id);
