-- An event must match its configuration resource kind. Record history and
-- future events remain outside this surface until explicitly supported.
CREATE FUNCTION project_configuration_audit_allows(event_type text, resource_type text)
RETURNS boolean LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path = pg_catalog AS $$
    SELECT (event_type, resource_type) IN (
        ('project.created', 'project'),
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
        ('automation.template_activated', 'automation_rule'),
        ('automation.rule_created', 'automation_rule'),
        ('automation.rule_updated', 'automation_rule'),
        ('automation.rule_paused', 'automation_rule')
    )
$$;

CREATE INDEX project_configuration_audit_chronology ON audit_events (tenant_id, project_id, occurred_at DESC, id DESC)
    WHERE project_configuration_audit_allows(event_type, resource_type);

CREATE INDEX project_configuration_audit_by_type ON audit_events (tenant_id, project_id, event_type, occurred_at DESC, id DESC)
    WHERE project_configuration_audit_allows(event_type, resource_type);

CREATE INDEX project_configuration_audit_by_member ON audit_events (tenant_id, project_id, actor_member_id, occurred_at DESC, id DESC)
    WHERE actor_member_id IS NOT NULL AND project_configuration_audit_allows(event_type, resource_type);
