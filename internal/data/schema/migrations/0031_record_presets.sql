-- aster:phase=expand
-- Reusable starting values for new work items of one type in one project.
CREATE TABLE record_presets (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id uuid NOT NULL,
    type_id text NOT NULL,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    title text NOT NULL DEFAULT '',
    attributes jsonb NOT NULL DEFAULT '{}'::jsonb,
    revision bigint NOT NULL DEFAULT 1,
    created_by_member_id text NOT NULL,
    created_at timestamp with time zone NOT NULL DEFAULT statement_timestamp(),
    updated_at timestamp with time zone NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (tenant_id, project_id, id),
    CONSTRAINT record_presets_id_check CHECK (uuid_extract_version(id) IS NOT DISTINCT FROM 7::smallint),
    CONSTRAINT record_presets_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT record_presets_description_check CHECK (char_length(description) <= 1000),
    CONSTRAINT record_presets_title_check CHECK (title = '' OR (title = btrim(title) AND char_length(title) BETWEEN 1 AND 200)),
    CONSTRAINT record_presets_attributes_check CHECK (jsonb_typeof(attributes) = 'object'),
    CONSTRAINT record_presets_revision_check CHECK (revision > 0),
    CONSTRAINT record_presets_timestamp_order CHECK (updated_at >= created_at),
    CONSTRAINT record_presets_type_fkey FOREIGN KEY (tenant_id, project_id, type_id)
        REFERENCES entity_types (tenant_id, project_id, id) ON DELETE CASCADE,
    CONSTRAINT record_presets_created_by_fkey FOREIGN KEY (tenant_id, created_by_member_id)
        REFERENCES tenant_members (tenant_id, id)
);

CREATE UNIQUE INDEX record_presets_name_idx
    ON record_presets (tenant_id, project_id, type_id, lower(name));

CREATE INDEX record_presets_list_idx
    ON record_presets (tenant_id, project_id, lower(name) COLLATE "C", id);
