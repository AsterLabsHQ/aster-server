CREATE TABLE task_template_applications (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    parent_id text NOT NULL,
    template_id text NOT NULL,
    id text NOT NULL,
    config_revision bigint NOT NULL,
    request_hash bytea NOT NULL CHECK (octet_length(request_hash) = 32),
    response jsonb NOT NULL CHECK (jsonb_typeof(response) = 'object'),
    PRIMARY KEY (tenant_id, project_id, parent_id, template_id),
    UNIQUE (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, parent_id) REFERENCES records (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, config_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision)
);

CREATE TABLE task_dependencies (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    task_id text NOT NULL,
    predecessor_id text NOT NULL CHECK (task_id <> predecessor_id),
    PRIMARY KEY (tenant_id, project_id, task_id, predecessor_id),
    FOREIGN KEY (tenant_id, project_id, task_id) REFERENCES tasks (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, predecessor_id) REFERENCES tasks (tenant_id, project_id, id)
);

CREATE INDEX task_dependencies_by_predecessor
    ON task_dependencies (tenant_id, project_id, predecessor_id, task_id);
