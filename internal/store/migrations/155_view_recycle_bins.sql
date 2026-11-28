ALTER TABLE project_views
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN deleted_by_member_id text,
    ADD CONSTRAINT project_view_deleted_actor_fk FOREIGN KEY (tenant_id, deleted_by_member_id)
        REFERENCES tenant_members (tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    ADD CONSTRAINT project_view_deleted_actor_requires_time CHECK (deleted_at IS NOT NULL OR deleted_by_member_id IS NULL);

ALTER TABLE panorama_views
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN deleted_by_member_id text,
    ADD CONSTRAINT panorama_view_deleted_actor_fk FOREIGN KEY (tenant_id, deleted_by_member_id)
        REFERENCES tenant_members (tenant_id, id) ON DELETE SET NULL (deleted_by_member_id),
    ADD CONSTRAINT panorama_view_deleted_actor_requires_time CHECK (deleted_at IS NOT NULL OR deleted_by_member_id IS NULL);

CREATE INDEX project_views_by_deletion ON project_views (tenant_id, project_id, deleted_at DESC, id DESC)
    WHERE deleted_at IS NOT NULL;
CREATE INDEX panorama_views_by_deletion ON panorama_views (tenant_id, space_id, deleted_at DESC, id DESC)
    WHERE deleted_at IS NOT NULL;

-- Restore events are emitted only after this migration. Existing index entries
-- keep the same predicate result, and future inserts use the expanded directory.
CREATE OR REPLACE FUNCTION project_configuration_audit_allows(event_type text, resource_type text)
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
        ('project.view_restored', 'project_view'),
        ('automation.template_activated', 'automation_rule'),
        ('automation.rule_created', 'automation_rule'),
        ('automation.rule_updated', 'automation_rule'),
        ('automation.rule_paused', 'automation_rule')
    )
$$;
