CREATE TABLE project_record_flows (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    config_revision bigint NOT NULL,
    type_id text NOT NULL,
    flow_key text NOT NULL,
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    PRIMARY KEY (tenant_id, project_id, config_revision, type_id, flow_key),
    FOREIGN KEY (tenant_id, project_id, config_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision)
);

ALTER TABLE records ADD COLUMN flow_key text;
ALTER TABLE records ADD CONSTRAINT records_pinned_flow_fk
    FOREIGN KEY (tenant_id, project_id, config_revision, type_id, flow_key)
    REFERENCES project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key);

CREATE TABLE record_role_assignments (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    role_id text NOT NULL,
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, record_id, role_id, member_id),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members (tenant_id, project_id, member_id)
);

CREATE INDEX record_role_assignments_by_member ON record_role_assignments (tenant_id, project_id, member_id, record_id);
