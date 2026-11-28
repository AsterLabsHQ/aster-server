ALTER TABLE project_template_upgrade_state ADD COLUMN automation_templates_revision bigint;

UPDATE project_template_upgrade_state AS state
SET automation_templates_revision = project.template_revision,
    excluded_sections = state.excluded_sections || '{"automationTemplates":true}'::jsonb
FROM projects AS project
WHERE project.tenant_id = state.tenant_id AND project.id = state.project_id;

ALTER TABLE project_template_upgrade_state
    ALTER COLUMN automation_templates_revision SET NOT NULL,
    ADD FOREIGN KEY (tenant_id, template_id, automation_templates_revision)
        REFERENCES project_template_revisions (tenant_id, template_id, revision);
