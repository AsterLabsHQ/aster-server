CREATE TABLE project_views (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    created_by text NOT NULL,
    visibility text NOT NULL CHECK (visibility IN ('private', 'shared')),
    revision bigint NOT NULL CHECK (revision > 0),
    settings jsonb NOT NULL CHECK (
        jsonb_typeof(settings) = 'object'
        AND settings ? 'visibility'
        AND (settings ->> 'visibility') IS NOT DISTINCT FROM visibility
    ),
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id),
    FOREIGN KEY (tenant_id, created_by) REFERENCES tenant_members (tenant_id, id)
);

CREATE INDEX project_views_by_owner ON project_views (tenant_id, project_id, created_by)
    WHERE visibility = 'private';
CREATE INDEX project_views_shared ON project_views (tenant_id, project_id)
    WHERE visibility = 'shared';
