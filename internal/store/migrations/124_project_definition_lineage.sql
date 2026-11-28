ALTER TABLE project_definition_drafts
    ADD COLUMN restored_from_revision bigint,
    ADD CONSTRAINT project_definition_draft_restore_order CHECK (restored_from_revision <= base_project_revision),
    ADD CONSTRAINT project_definition_draft_restore_source_fk
        FOREIGN KEY (tenant_id, project_id, restored_from_revision)
        REFERENCES project_definition_releases (tenant_id, project_id, revision);

ALTER TABLE project_definition_releases
    ADD COLUMN restored_from_revision bigint,
    ADD CONSTRAINT project_definition_release_restore_order CHECK (restored_from_revision <= base_project_revision),
    ADD CONSTRAINT project_definition_release_restore_source_fk
        FOREIGN KEY (tenant_id, project_id, restored_from_revision)
        REFERENCES project_definition_releases (tenant_id, project_id, revision);
