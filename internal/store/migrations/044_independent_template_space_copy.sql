ALTER TABLE space_template_copies
    ALTER COLUMN source_space_release_revision DROP NOT NULL,
    ADD COLUMN source_owns_definition boolean
        GENERATED ALWAYS AS (source_space_release_revision IS NULL) STORED,
    ADD CONSTRAINT space_template_copy_source_definition_fk
        FOREIGN KEY (tenant_id, source_space_id, source_template_id, source_template_revision, source_owns_definition)
        REFERENCES project_template_revisions (tenant_id, space_id, template_id, revision, owns_definition);
