CREATE OR REPLACE VIEW active_projects WITH (security_invoker = true) AS
SELECT tenant_id, id, name, space_id, current_config_revision, template_id, template_revision,
    created_at, updated_at, lifecycle_revision
FROM projects WHERE deleted_at IS NULL;

-- The two lifecycle event types have never been stored, so existing partial
-- audit indexes retain the same predicate result for all existing rows.
CREATE OR REPLACE FUNCTION project_configuration_audit_allows(event_type text, resource_type text)
RETURNS boolean LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path = pg_catalog AS $$
    SELECT (event_type, resource_type) IN (
        ('project.created', 'project'),
        ('project.deleted', 'project_lifecycle'),
        ('project.restored', 'project_lifecycle'),
        ('project.config_published', 'project_config'),
        ('project.definition_draft_restored', 'project_definition_draft'),
        ('project.space_release_adopted', 'project_config'),
        ('project.template_created', 'project_template'),
        ('project.template_published', 'project_template'),
        ('project.template_upgraded', 'project_config'),
        ('project.member_added', 'project_member'),
        ('project.member_role_changed', 'project_member'),
        ('project.member_removed', 'project_member'),
        ('project.role_default_bindings_updated', 'project_role_default_bindings'),
        ('project.cross_space_field_bindings_updated', 'project_cross_space_field_bindings'),
        ('project.cross_project_date_rule_bindings_updated', 'project'),
        ('project.view_created', 'project_view'),
        ('project.view_updated', 'project_view'),
        ('project.view_deleted', 'project_view'),
        ('project.view_restored', 'project_view'),
        ('automation.template_activated', 'automation_rule'),
        ('automation.rule_created', 'automation_rule'),
        ('automation.rule_updated', 'automation_rule'),
        ('automation.rule_paused', 'automation_rule')
    )
$$;
