CREATE TABLE project_view_group_grants (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    view_id text NOT NULL,
    group_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('viewer', 'collaborator')),
    PRIMARY KEY (tenant_id, project_id, view_id, group_id),
    FOREIGN KEY (tenant_id, project_id, view_id) REFERENCES project_views (tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX project_view_group_grants_by_group ON project_view_group_grants (tenant_id, group_id, project_id, view_id);
