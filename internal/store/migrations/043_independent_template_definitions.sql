ALTER TABLE project_templates
    DROP CONSTRAINT project_template_space_release_pair,
    ADD CONSTRAINT project_template_owned_space_fk FOREIGN KEY (tenant_id, space_id)
        REFERENCES spaces (tenant_id, id),
    ADD CONSTRAINT project_template_definition_source_check CHECK (
        (space_id IS NULL AND space_release_revision IS NULL AND NOT (snapshot ? 'definition')) OR
        (space_id IS NOT NULL AND space_release_revision IS NOT NULL AND NOT (snapshot ? 'definition')) OR
        (space_id IS NOT NULL AND space_release_revision IS NULL
            AND jsonb_typeof(snapshot->'definition') IS NOT DISTINCT FROM 'object')
    );

ALTER TABLE project_template_drafts
    DROP CONSTRAINT project_template_drafts_check,
    ADD CONSTRAINT project_template_draft_definition_source_check CHECK (
        (space_id IS NULL AND space_release_revision IS NULL AND NOT (snapshot ? 'definition')) OR
        (space_id IS NOT NULL AND space_release_revision IS NOT NULL AND NOT (snapshot ? 'definition')) OR
        (space_id IS NOT NULL AND space_release_revision IS NULL
            AND jsonb_typeof(snapshot->'definition') IS NOT DISTINCT FROM 'object')
    );

ALTER TABLE project_template_revisions
    DROP CONSTRAINT project_template_revisions_check,
    ADD CONSTRAINT project_template_release_definition_source_check CHECK (
        (space_id IS NULL AND space_release_revision IS NULL AND NOT (snapshot ? 'definition')) OR
        (space_id IS NOT NULL AND space_release_revision IS NOT NULL AND NOT (snapshot ? 'definition')) OR
        (space_id IS NOT NULL AND space_release_revision IS NULL
            AND jsonb_typeof(snapshot->'definition') IS NOT DISTINCT FROM 'object')
    ),
    ADD COLUMN owns_definition boolean GENERATED ALWAYS AS (snapshot ? 'definition') STORED,
    ADD CONSTRAINT project_template_release_scoped_unique UNIQUE (tenant_id, space_id, template_id, revision, owns_definition);

ALTER TABLE project_config_revisions
    DROP CONSTRAINT project_config_space_release_pair,
    ADD COLUMN definition_template_id text,
    ADD COLUMN definition_template_revision bigint,
    ADD COLUMN definition_is_independent boolean GENERATED ALWAYS AS (definition_template_id IS NOT NULL) STORED,
    ADD CONSTRAINT project_config_definition_source_check CHECK (
        (space_id IS NULL AND space_release_revision IS NULL
            AND definition_template_id IS NULL AND definition_template_revision IS NULL) OR
        (space_id IS NOT NULL AND space_release_revision IS NOT NULL
            AND definition_template_id IS NULL AND definition_template_revision IS NULL) OR
        (space_id IS NOT NULL AND space_release_revision IS NULL
            AND definition_template_id IS NOT NULL AND definition_template_revision IS NOT NULL)
    ),
    ADD CONSTRAINT project_config_template_definition_fk
        FOREIGN KEY (tenant_id, space_id, definition_template_id, definition_template_revision, definition_is_independent)
        REFERENCES project_template_revisions (tenant_id, space_id, template_id, revision, owns_definition);

CREATE INDEX project_config_by_template_definition
    ON project_config_revisions (tenant_id, space_id, definition_template_id, definition_template_revision)
    WHERE definition_template_id IS NOT NULL;
