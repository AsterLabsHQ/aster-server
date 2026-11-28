CREATE TABLE project_definition_drafts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    base_project_revision bigint NOT NULL CHECK (base_project_revision > 0),
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    PRIMARY KEY (tenant_id, project_id),
    FOREIGN KEY (tenant_id, project_id, base_project_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision)
);

CREATE TABLE project_definition_releases (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    revision bigint NOT NULL,
    draft_revision bigint NOT NULL CHECK (draft_revision > 0),
    base_project_revision bigint NOT NULL CHECK (revision = base_project_revision + 1),
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    published_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, revision),
    UNIQUE (tenant_id, project_id, draft_revision),
    FOREIGN KEY (tenant_id, project_id, base_project_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision)
);

ALTER TABLE project_config_revisions
    ADD COLUMN definition_project_revision bigint,
    ADD CONSTRAINT project_config_definition_project_exclusive CHECK (
        definition_project_revision IS NULL OR (space_id IS NULL AND definition_project_revision <= revision)
    ),
    ADD CONSTRAINT project_config_definition_project_fk
        FOREIGN KEY (tenant_id, project_id, definition_project_revision)
        REFERENCES project_definition_releases (tenant_id, project_id, revision);

CREATE INDEX project_config_by_project_definition
    ON project_config_revisions (tenant_id, project_id, definition_project_revision)
    WHERE definition_project_revision IS NOT NULL;
