CREATE TABLE panorama_views (
    tenant_id text NOT NULL,
    space_id text NOT NULL,
    id text NOT NULL,
    created_by text NOT NULL,
    visibility text NOT NULL CHECK (visibility IN ('private', 'shared')),
    revision bigint NOT NULL CHECK (revision > 0),
    settings jsonb NOT NULL CHECK (
        jsonb_typeof(settings) = 'object'
        AND (settings ->> 'spaceId') IS NOT DISTINCT FROM space_id
        AND (settings ->> 'visibility') IS NOT DISTINCT FROM visibility
    ),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES spaces (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, created_by) REFERENCES tenant_members (tenant_id, id)
);

CREATE INDEX panorama_views_by_space ON panorama_views (tenant_id, space_id) WHERE visibility = 'shared';
CREATE INDEX panorama_views_by_owner ON panorama_views (tenant_id, created_by) WHERE visibility = 'private';
