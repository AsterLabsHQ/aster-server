ALTER TABLE space_template_sync_links
    ALTER COLUMN initial_space_release_revision DROP NOT NULL,
    ALTER COLUMN applied_space_release_revision DROP NOT NULL,
    ADD COLUMN source_owns_definition boolean
        GENERATED ALWAYS AS (initial_space_release_revision IS NULL) STORED,
    ADD CONSTRAINT space_template_sync_source_mode_check
        CHECK ((initial_space_release_revision IS NULL) = (applied_space_release_revision IS NULL)),
    ADD CONSTRAINT space_template_sync_initial_definition_fk
        FOREIGN KEY (tenant_id, source_space_id, source_template_id, initial_template_revision, source_owns_definition)
        REFERENCES project_template_revisions (tenant_id, space_id, template_id, revision, owns_definition),
    ADD CONSTRAINT space_template_sync_applied_definition_fk
        FOREIGN KEY (tenant_id, source_space_id, source_template_id, applied_template_revision, source_owns_definition)
        REFERENCES project_template_revisions (tenant_id, space_id, template_id, revision, owns_definition);
