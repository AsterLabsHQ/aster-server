ALTER TABLE project_views
    ADD COLUMN access_mode text NOT NULL DEFAULT 'project',
    ADD CONSTRAINT project_views_access_mode CHECK (
        access_mode IN ('project', 'restricted') AND (visibility = 'shared' OR access_mode = 'project')
        AND NOT (settings ? 'access')
    );

CREATE TABLE project_view_member_grants (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    view_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('viewer', 'collaborator')),
    PRIMARY KEY (tenant_id, project_id, view_id, member_id),
    FOREIGN KEY (tenant_id, project_id, view_id) REFERENCES project_views (tenant_id, project_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, project_id, member_id) REFERENCES project_members (tenant_id, project_id, member_id) ON DELETE CASCADE
);

CREATE INDEX project_view_member_grants_by_member ON project_view_member_grants (tenant_id, project_id, member_id, view_id);
