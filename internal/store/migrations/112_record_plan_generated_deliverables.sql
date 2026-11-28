CREATE TABLE record_plan_generated_deliverables (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    source_system_id uuid NOT NULL,
    source_node_id text NOT NULL,
    source_workflow_id text NOT NULL,
    source_workflow_epoch bigint NOT NULL DEFAULT 0 CHECK (source_workflow_epoch >= 0),
    binding_id text NOT NULL CHECK (binding_id <> ''),
    source_config_revision bigint NOT NULL CHECK (source_config_revision > 0),
    deliverable_system_id uuid NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, project_id, source_system_id, source_workflow_epoch, source_node_id, binding_id),
    UNIQUE (tenant_id, project_id, deliverable_system_id),
    CHECK ((source_node_id = '') = (source_workflow_id = '')),
    CHECK (source_node_id <> '' OR source_workflow_epoch = 0),
    CHECK (source_system_id <> deliverable_system_id),
    FOREIGN KEY (tenant_id, project_id, source_system_id)
        REFERENCES records (tenant_id, project_id, system_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, deliverable_system_id)
        REFERENCES records (tenant_id, project_id, system_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, source_config_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision)
);
