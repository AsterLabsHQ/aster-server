ALTER TABLE project_templates
    ADD COLUMN space_id text,
    ADD COLUMN space_release_revision bigint,
    ADD CONSTRAINT project_template_space_release_pair CHECK ((space_id IS NULL) = (space_release_revision IS NULL)),
    ADD CONSTRAINT project_template_space_release_fk FOREIGN KEY (tenant_id, space_id, space_release_revision)
        REFERENCES space_config_releases (tenant_id, space_id, revision);

CREATE INDEX project_templates_by_space_release ON project_templates (tenant_id, space_id, space_release_revision)
    WHERE space_id IS NOT NULL;
