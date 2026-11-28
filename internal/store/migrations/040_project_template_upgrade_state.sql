ALTER TABLE projects
    ADD CONSTRAINT projects_creation_template_identity UNIQUE (tenant_id, id, template_id);

CREATE TABLE project_template_upgrade_state (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    template_id text NOT NULL,
    space_configuration_revision bigint NOT NULL,
    modules_revision bigint NOT NULL,
    task_templates_revision bigint NOT NULL,
    shared_views_revision bigint NOT NULL,
    excluded_sections jsonb NOT NULL CHECK (jsonb_typeof(excluded_sections) = 'object'),
    view_ids jsonb NOT NULL CHECK (jsonb_typeof(view_ids) = 'object'),
    module_base jsonb NOT NULL CHECK (jsonb_typeof(module_base) = 'array'),
    legacy_view_mapping_incomplete boolean NOT NULL,
    PRIMARY KEY (tenant_id, project_id),
    FOREIGN KEY (tenant_id, project_id, template_id)
        REFERENCES projects (tenant_id, id, template_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, template_id, space_configuration_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, revision),
    FOREIGN KEY (tenant_id, template_id, modules_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, revision),
    FOREIGN KEY (tenant_id, template_id, task_templates_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, revision),
    FOREIGN KEY (tenant_id, template_id, shared_views_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, revision)
);
