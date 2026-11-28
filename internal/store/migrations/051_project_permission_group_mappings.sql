CREATE TABLE project_permission_group_mappings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    source_group_id text NOT NULL CHECK (source_group_id ~ '^[A-Za-z0-9_.-]{1,128}$'),
    target_group_id text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, source_group_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, target_group_id) REFERENCES tenant_permission_groups (tenant_id, id),
    CHECK (source_group_id <> target_group_id)
);

CREATE INDEX project_permission_group_mappings_target_idx
    ON project_permission_group_mappings (tenant_id, target_group_id);
