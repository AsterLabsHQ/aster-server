ALTER TABLE tasks ADD CONSTRAINT tasks_direct_owner_key UNIQUE (tenant_id, project_id, id, owner_id);

CREATE TABLE record_node_task_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    task_id text NOT NULL,
    task_system_id uuid NOT NULL,
    owner_id text NOT NULL,
    owner_system_id uuid NOT NULL,
    owner_type_id text NOT NULL,
    owner_flow_revision bigint NOT NULL,
    owner_flow_key text NOT NULL,
    owner_workflow_epoch bigint NOT NULL CHECK (owner_workflow_epoch >= 0),
    owner_node_id text NOT NULL CHECK (owner_node_id COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'),
    PRIMARY KEY (tenant_id, project_id, task_id),
    FOREIGN KEY (tenant_id, project_id, task_id, owner_id)
        REFERENCES tasks (tenant_id, project_id, id, owner_id),
    FOREIGN KEY (tenant_id, project_id, task_id, task_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    FOREIGN KEY (tenant_id, project_id, owner_id, owner_system_id)
        REFERENCES records (tenant_id, project_id, id, system_id),
    FOREIGN KEY (tenant_id, project_id, owner_flow_revision, owner_type_id, owner_flow_key)
        REFERENCES project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key)
);

CREATE INDEX record_node_task_bindings_by_owner ON record_node_task_bindings (
    tenant_id, project_id, owner_system_id, owner_flow_revision, owner_flow_key, owner_workflow_epoch, owner_node_id, task_id
);
