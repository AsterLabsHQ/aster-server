CREATE TABLE project_cross_project_date_rule_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    bindings jsonb NOT NULL CHECK (jsonb_typeof(bindings) = 'array' AND jsonb_array_length(bindings) <= 128),
    PRIMARY KEY (tenant_id, project_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE
);
