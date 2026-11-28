ALTER TABLE panorama_views
    ADD COLUMN access_mode text NOT NULL DEFAULT 'space',
    ADD CONSTRAINT panorama_views_access_mode CHECK (
        access_mode IN ('space', 'restricted') AND (visibility = 'shared' OR access_mode = 'space')
        AND NOT (settings ? 'access')
    );

CREATE TABLE panorama_view_member_grants (
    tenant_id text NOT NULL,
    view_id text NOT NULL,
    member_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('viewer', 'collaborator')),
    PRIMARY KEY (tenant_id, view_id, member_id),
    FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, member_id) REFERENCES tenant_members (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX panorama_view_member_grants_by_member ON panorama_view_member_grants (tenant_id, member_id, view_id);

CREATE TABLE panorama_view_group_grants (
    tenant_id text NOT NULL,
    view_id text NOT NULL,
    group_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('viewer', 'collaborator')),
    PRIMARY KEY (tenant_id, view_id, group_id),
    FOREIGN KEY (tenant_id, view_id) REFERENCES panorama_views (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, group_id) REFERENCES tenant_permission_groups (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX panorama_view_group_grants_by_group ON panorama_view_group_grants (tenant_id, group_id, view_id);
