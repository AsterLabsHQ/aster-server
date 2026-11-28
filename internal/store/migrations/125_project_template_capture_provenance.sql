ALTER TABLE project_template_drafts
    ADD COLUMN source_project_config_revision bigint,
    ADD CONSTRAINT project_template_draft_source_config_requires_project CHECK (
        source_project_config_revision IS NULL OR source_project_id IS NOT NULL
    ),
    ADD CONSTRAINT project_template_draft_source_config_fk
        FOREIGN KEY (tenant_id, source_project_id, source_project_config_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision);

ALTER TABLE project_template_revisions
    ADD COLUMN source_project_id text,
    ADD COLUMN source_project_config_revision bigint,
    ADD CONSTRAINT project_template_release_source_config_pair CHECK (
        (source_project_id IS NULL) = (source_project_config_revision IS NULL)
    ),
    ADD CONSTRAINT project_template_release_source_project_space_fk
        FOREIGN KEY (tenant_id, space_id, source_project_id)
        REFERENCES projects (tenant_id, space_id, id),
    ADD CONSTRAINT project_template_release_source_config_fk
        FOREIGN KEY (tenant_id, source_project_id, source_project_config_revision)
        REFERENCES project_config_revisions (tenant_id, project_id, revision);
