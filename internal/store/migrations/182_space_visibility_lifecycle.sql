ALTER TABLE spaces
    ADD COLUMN lifecycle_revision bigint NOT NULL DEFAULT 1 CHECK (lifecycle_revision > 0),
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN deleted_by_member_id text,
    ADD CONSTRAINT spaces_tombstone_complete CHECK (
        (deleted_at IS NULL AND deleted_by_member_id IS NULL)
        OR (deleted_at IS NOT NULL AND deleted_by_member_id IS NOT NULL AND lifecycle_revision > 1)
    ),
    ADD CONSTRAINT spaces_deleted_by_member_fkey FOREIGN KEY (tenant_id, deleted_by_member_id)
        REFERENCES tenant_members (tenant_id, id);

CREATE INDEX spaces_recycle_bin
    ON spaces (tenant_id, deleted_at DESC, id DESC) WHERE deleted_at IS NOT NULL;

CREATE VIEW active_spaces WITH (security_invoker = true) AS
SELECT tenant_id, id, name, icon_key, base_time_zone, show_late_nodes, settings_revision,
    created_at, updated_at, lifecycle_revision
FROM spaces WHERE deleted_at IS NULL;

CREATE OR REPLACE VIEW active_projects WITH (security_invoker = true) AS
SELECT project.tenant_id, project.id, project.name, project.space_id, project.current_config_revision,
    project.template_id, project.template_revision, project.created_at, project.updated_at, project.lifecycle_revision
FROM projects project JOIN active_spaces space ON (space.tenant_id, space.id) = (project.tenant_id, project.space_id)
WHERE project.deleted_at IS NULL;

CREATE FUNCTION project_scope_is_active(scope_tenant text, scope_project text)
RETURNS boolean LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT EXISTS (SELECT 1 FROM active_projects project WHERE (project.tenant_id, project.id) = (scope_tenant, scope_project))
$$;

CREATE OR REPLACE FUNCTION customer_event_project_scopes_active(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS boolean LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT NOT EXISTS (
        SELECT 1 FROM projects project
        JOIN spaces space ON (space.tenant_id, space.id) = (project.tenant_id, project.space_id)
        WHERE project.tenant_id = scope_tenant AND (project.deleted_at IS NOT NULL OR space.deleted_at IS NOT NULL)
          AND (project.id = scope_project OR (
              source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
              AND project.id IN (event_payload #>> '{data,sourceProjectId}', event_payload #>> '{data,targetProjectId}')
          ))
    )
$$;
