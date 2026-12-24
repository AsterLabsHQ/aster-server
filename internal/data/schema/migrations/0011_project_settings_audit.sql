-- aster:phase=expand
-- Show changed project settings in the configuration audit. Partial indexes use
-- this function. No event of the new type exists yet, so they stay complete.
CREATE OR REPLACE FUNCTION project_configuration_audit_allows(event_type text, resource_type text) RETURNS boolean
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog'
    AS $$
    SELECT (event_type, resource_type) IN (
        ('project.created', 'project'),
        ('project.settings_updated', 'project_settings'),
        ('project.deleted', 'project_lifecycle'),
        ('project.restored', 'project_lifecycle'),
        ('project.config_published', 'project_config'),
        ('project.definition_draft_restored', 'project_definition_draft'),
        ('project.template_created', 'project_template'),
        ('project.type_reuse_created', 'work_item_type_reuse'),
        ('project.type_reuse_approved', 'work_item_type_reuse'),
        ('project.type_reuse_synced', 'work_item_type_reuse'),
        ('project.type_reuse_blocked', 'work_item_type_reuse'),
        ('project.type_reuse_detached', 'work_item_type_reuse'),
        ('project.member_added', 'project_member'),
        ('project.member_role_changed', 'project_member'),
        ('project.member_removed', 'project_member'),
        ('project.role_default_bindings_updated', 'project_role_default_bindings'),
        ('project.cross_space_field_bindings_updated', 'project_cross_space_field_bindings'),
        ('project.cross_space_relation_proposed', 'cross_space_relation'),
        ('project.cross_space_relation_accepted', 'cross_space_relation'),
        ('project.cross_space_relation_revoked', 'cross_space_relation'),
        ('project.cross_space_sync_grant_updated', 'cross_space_sync_grant'),
        ('project.cross_space_sync_rule_updated', 'cross_space_sync_rule'),
        ('project.cross_space_flow_grant_updated', 'cross_space_flow_grant'),
        ('project.cross_space_flow_rules_updated', 'cross_space_flow_rule'),
        ('project.cross_space_node_sync_grant_updated', 'cross_space_node_sync_grant'),
        ('project.cross_space_node_sync_rules_updated', 'cross_space_node_sync_rule'),
        ('project.cross_project_date_rule_bindings_updated', 'project'),
        ('project.view_created', 'project_view'),
        ('project.view_updated', 'project_view'),
        ('project.view_deleted', 'project_view'),
        ('project.view_restored', 'project_view'),
        ('project.metric_chart_created', 'metric_chart'),
        ('project.metric_chart_updated', 'metric_chart'),
        ('project.metric_chart_deleted', 'metric_chart'),
        ('project.metric_chart_restored', 'metric_chart'),
        ('project.metric_board_created', 'metric_board'),
        ('project.metric_board_updated', 'metric_board'),
        ('project.metric_board_access_updated', 'metric_board'),
        ('project.metric_board_deleted', 'metric_board'),
        ('project.metric_board_restored', 'metric_board'),
        ('automation.template_activated', 'automation_rule'),
        ('automation.rule_created', 'automation_rule'),
        ('automation.rule_updated', 'automation_rule'),
        ('automation.rule_paused', 'automation_rule'),
        ('automation.rule_deleted', 'automation_rule')
    )
$$;
