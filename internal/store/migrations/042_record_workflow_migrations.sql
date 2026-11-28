ALTER TABLE records
    DROP CONSTRAINT records_pinned_flow_fk,
    ADD COLUMN flow_revision_override bigint,
    ADD COLUMN flow_config_revision bigint GENERATED ALWAYS AS (
        CASE WHEN flow_key IS NOT NULL THEN COALESCE(flow_revision_override, config_revision) END
    ) STORED,
    ADD CONSTRAINT records_flow_revision_override_requires_pin
        CHECK (flow_revision_override IS NULL OR flow_key IS NOT NULL),
    ADD CONSTRAINT records_pinned_flow_fk
        FOREIGN KEY (tenant_id, project_id, flow_config_revision, type_id, flow_key)
        REFERENCES project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key);

CREATE TABLE record_workflow_migrations (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    record_id text NOT NULL,
    id text NOT NULL,
    type_id text NOT NULL,
    record_revision bigint NOT NULL CHECK (record_revision > 1),
    source_config_revision bigint NOT NULL,
    target_config_revision bigint NOT NULL,
    source_workflow_id text,
    target_workflow_id text NOT NULL,
    source_status_id text NOT NULL,
    target_status_id text NOT NULL,
    actor_member_id text NOT NULL,
    details jsonb NOT NULL CHECK (jsonb_typeof(details) = 'object'),
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, record_id, id),
    UNIQUE (tenant_id, project_id, record_id, record_revision),
    FOREIGN KEY (tenant_id, project_id, record_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, source_config_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision),
    FOREIGN KEY (tenant_id, project_id, target_config_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision),
    FOREIGN KEY (tenant_id, project_id, source_config_revision, type_id, source_workflow_id)
        REFERENCES project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key),
    FOREIGN KEY (tenant_id, project_id, target_config_revision, type_id, target_workflow_id)
        REFERENCES project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key),
    FOREIGN KEY (tenant_id, actor_member_id) REFERENCES tenant_members (tenant_id, id)
);
