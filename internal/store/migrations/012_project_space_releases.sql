ALTER TABLE projects ADD CONSTRAINT projects_tenant_space_id_unique UNIQUE (tenant_id, space_id, id);
DROP INDEX projects_by_space;

ALTER TABLE project_config_revisions
    ADD COLUMN space_id text,
    ADD COLUMN space_release_revision bigint,
    ADD CONSTRAINT project_config_space_release_pair CHECK ((space_id IS NULL) = (space_release_revision IS NULL)),
    ADD CONSTRAINT project_config_owned_space_fk FOREIGN KEY (tenant_id, space_id, project_id)
        REFERENCES projects (tenant_id, space_id, id),
    ADD CONSTRAINT project_config_space_release_fk FOREIGN KEY (tenant_id, space_id, space_release_revision)
        REFERENCES space_config_releases (tenant_id, space_id, revision);

CREATE INDEX project_config_by_space_release ON project_config_revisions (tenant_id, space_id, space_release_revision)
    WHERE space_release_revision IS NOT NULL;
