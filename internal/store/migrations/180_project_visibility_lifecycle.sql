ALTER TABLE projects
    ADD COLUMN lifecycle_revision bigint NOT NULL DEFAULT 1 CHECK (lifecycle_revision > 0),
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN deleted_by_member_id text,
    ADD CONSTRAINT projects_tombstone_complete CHECK (
        (deleted_at IS NULL AND deleted_by_member_id IS NULL)
        OR (deleted_at IS NOT NULL AND deleted_by_member_id IS NOT NULL AND lifecycle_revision > 1)
    ),
    ADD CONSTRAINT projects_deleted_by_member_fkey FOREIGN KEY (tenant_id, deleted_by_member_id)
        REFERENCES tenant_members (tenant_id, id);

CREATE INDEX projects_recycle_bin
    ON projects (tenant_id, deleted_at DESC, id DESC) WHERE deleted_at IS NOT NULL;

CREATE VIEW active_projects WITH (security_invoker = true) AS
SELECT tenant_id, id, name, space_id, current_config_revision, template_id, template_revision, created_at, updated_at
FROM projects WHERE deleted_at IS NULL;

CREATE FUNCTION customer_event_project_scopes_active(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS boolean LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT NOT EXISTS (
        SELECT 1 FROM projects project
        WHERE project.tenant_id = scope_tenant AND project.deleted_at IS NOT NULL
          AND (project.id = scope_project OR (
              source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
              AND project.id IN (event_payload #>> '{data,sourceProjectId}', event_payload #>> '{data,targetProjectId}')
          ))
    )
$$;

CREATE OR REPLACE FUNCTION subscription_customer_event(scope_tenant text, scope_project text, source_type text,
    event_payload jsonb, consumer_installation text)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE WHEN source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked') THEN (
        SELECT project_customer_event(scope_tenant, scope_project, source_type, event_payload)
        FROM event_outbox o
        JOIN cross_space_event_authorizations captured_grant ON (captured_grant.event_id, captured_grant.installation_id) =
            (o.event_id, consumer_installation)
        JOIN application_installations installation ON (installation.tenant_id, installation.id) =
            (o.tenant_id, captured_grant.installation_id)
        JOIN application_project_grants source_grant ON (source_grant.tenant_id, source_grant.installation_id, source_grant.project_id, source_grant.authorization_id) =
            (o.tenant_id, installation.id, event_payload #>> '{data,sourceProjectId}', captured_grant.source_authorization_id)
        JOIN application_project_grants target_grant ON (target_grant.tenant_id, target_grant.installation_id, target_grant.project_id, target_grant.authorization_id) =
            (o.tenant_id, installation.id, event_payload #>> '{data,targetProjectId}', captured_grant.target_authorization_id)
        WHERE (o.tenant_id, o.project_id, o.event_type, o.event_id) =
            (scope_tenant, scope_project, source_type, event_payload->>'event_id')
          AND o.customer_visible AND o.cross_space_authorizations_captured
          AND o.customer_payload->'event_id' = event_payload->'event_id'
          AND o.customer_payload->'resource' = event_payload->'resource'
          AND o.customer_payload->'data' = event_payload->'data'
          AND installation.revoked_at IS NULL AND 'events:read' = ANY(installation.authorized_scopes)
    ) ELSE project_customer_event(scope_tenant, scope_project, source_type, event_payload) END
    WHERE customer_event_project_scopes_active(scope_tenant, scope_project, source_type, event_payload)
$$;
