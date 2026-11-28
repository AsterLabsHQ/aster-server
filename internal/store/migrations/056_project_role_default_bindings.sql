CREATE TABLE project_role_default_binding_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    PRIMARY KEY (tenant_id, project_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE project_role_default_binding_members (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    binding_key text NOT NULL CHECK (binding_key ~ '^[A-Za-z0-9_.-]{1,128}$'),
    member_id text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, binding_key, member_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES project_role_default_binding_revisions (tenant_id, project_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members (tenant_id, project_id, member_id) ON DELETE CASCADE
);

CREATE INDEX project_role_default_binding_members_member_idx
    ON project_role_default_binding_members (tenant_id, project_id, member_id);
