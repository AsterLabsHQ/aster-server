ALTER TABLE event_outbox
    ADD COLUMN cross_space_authorizations_captured boolean NOT NULL DEFAULT false;

CREATE TABLE cross_space_event_authorizations (
    event_id text NOT NULL REFERENCES event_outbox (event_id) ON DELETE CASCADE,
    installation_id text NOT NULL,
    source_authorization_id bigint NOT NULL CHECK (source_authorization_id > 0),
    target_authorization_id bigint NOT NULL CHECK (target_authorization_id > 0),
    PRIMARY KEY (event_id, installation_id),
    CHECK (source_authorization_id <> target_authorization_id)
);

CREATE INDEX application_project_grants_by_project
    ON application_project_grants (tenant_id, project_id, installation_id);

-- The writer already holds both project locks. Do not lock recipient installations
-- or keep foreign keys to mutable grants. One-time capture also seals an empty audience.
CREATE FUNCTION capture_cross_space_event_authorizations(scope_tenant text, outbox_event_id text,
    source_project text, target_project text)
RETURNS void LANGUAGE sql VOLATILE RETURNS NULL ON NULL INPUT AS $$
    WITH captured AS (
        UPDATE event_outbox o SET cross_space_authorizations_captured = true
        WHERE (o.tenant_id, o.event_id) = (scope_tenant, outbox_event_id)
          AND o.project_id IN (source_project, target_project) AND source_project <> target_project
          AND o.event_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
          AND o.customer_visible AND NOT o.cross_space_authorizations_captured
          AND o.customer_payload->'event_id' = to_jsonb(o.event_id)
          AND o.customer_payload #> '{data,sourceProjectId}' = to_jsonb(source_project)
          AND o.customer_payload #> '{data,targetProjectId}' = to_jsonb(target_project)
        RETURNING o.tenant_id, o.event_id
    )
    INSERT INTO cross_space_event_authorizations (event_id, installation_id, source_authorization_id, target_authorization_id)
    SELECT captured.event_id, source_grant.installation_id, source_grant.authorization_id, target_grant.authorization_id
    FROM captured
    JOIN application_project_grants source_grant ON (source_grant.tenant_id, source_grant.project_id) = (captured.tenant_id, source_project)
    JOIN application_project_grants target_grant ON (target_grant.tenant_id, target_grant.installation_id, target_grant.project_id) =
        (source_grant.tenant_id, source_grant.installation_id, target_project)
    JOIN application_installations installation ON (installation.tenant_id, installation.id) =
        (source_grant.tenant_id, source_grant.installation_id)
    WHERE installation.revoked_at IS NULL AND 'events:read' = ANY(installation.authorized_scopes)
$$;

CREATE FUNCTION project_cross_space_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT jsonb_set(event_payload, '{data}', jsonb_build_object(
        'relationId', definition.id,
        'sourceProjectId', source.project_id, 'sourceRecordId', source.id,
        'targetProjectId', target.project_id, 'targetRecordId', target.id))
    FROM cross_space_relations definition
    JOIN projects source_project ON (source_project.tenant_id, source_project.space_id, source_project.id) =
        (definition.tenant_id, definition.source_space_id, event_payload #>> '{data,sourceProjectId}')
    JOIN projects target_project ON (target_project.tenant_id, target_project.space_id, target_project.id) =
        (definition.tenant_id, definition.target_space_id, event_payload #>> '{data,targetProjectId}')
    JOIN records source ON (source.tenant_id, source.project_id, source.type_id, source.id) =
        (source_project.tenant_id, source_project.id, definition.source_type_id, event_payload #>> '{data,sourceRecordId}')
    JOIN records target ON (target.tenant_id, target.project_id, target.type_id, target.id) =
        (target_project.tenant_id, target_project.id, definition.target_type_id, event_payload #>> '{data,targetRecordId}')
    JOIN project_config_revisions source_config ON (source_config.tenant_id, source_config.project_id, source_config.revision) =
        (source.tenant_id, source.project_id, COALESCE(source.flow_config_revision, source.config_revision))
    JOIN project_config_revisions target_config ON (target_config.tenant_id, target_config.project_id, target_config.revision) =
        (target.tenant_id, target.project_id, COALESCE(target.flow_config_revision, target.config_revision))
    JOIN entity_types source_kind ON (source_kind.tenant_id, source_kind.project_id, source_kind.id) =
        (source.tenant_id, source.project_id, source.type_id)
    JOIN entity_types target_kind ON (target_kind.tenant_id, target_kind.project_id, target_kind.id) =
        (target.tenant_id, target.project_id, target.type_id)
    WHERE (definition.tenant_id, definition.id) = (scope_tenant, event_payload #>> '{data,relationId}')
      AND definition.state = 'active'
      AND scope_project IN (source_project.id, target_project.id)
      AND source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = to_jsonb(source_type)
      AND event_payload->'schema_version' = '1'::jsonb AND event_payload->>'schema_version' = '1'
      AND jsonb_typeof(event_payload->'event_id') = 'string'
      AND event_payload->>'event_id' ~ '^[A-Za-z0-9_.-]{1,128}$'
      AND jsonb_typeof(event_payload->'occurred_at') = 'string'
      AND event_payload #> '{resource,type}' = '"cross_space_link"'::jsonb
      AND jsonb_typeof(event_payload #> '{resource,id}') = 'string'
      AND event_payload #>> '{resource,id}' ~ '^[A-Za-z0-9_.-]{1,128}$'
      AND NOT (event_payload->'resource' ? 'revision')
      AND event_payload #> '{data,relationId}' = to_jsonb(definition.id)
      AND event_payload #> '{data,sourceProjectId}' = to_jsonb(source.project_id)
      AND event_payload #> '{data,sourceRecordId}' = to_jsonb(source.id)
      AND event_payload #> '{data,targetProjectId}' = to_jsonb(target.project_id)
      AND event_payload #> '{data,targetRecordId}' = to_jsonb(target.id)
      AND source.archived_at IS NULL AND target.archived_at IS NULL
      AND source_config.definition_template_id IS NOT DISTINCT FROM definition.source_template_id
      AND target_config.definition_template_id IS NOT DISTINCT FROM definition.target_template_id
      AND (source_config.definition_template_id IS NOT NULL OR source_config.space_release_revision IS NOT NULL)
      AND (target_config.definition_template_id IS NOT NULL OR target_config.space_release_revision IS NOT NULL)
      AND (cardinality(definition.source_workflow_ids) = 0 OR source.flow_key = ANY(definition.source_workflow_ids))
      AND (cardinality(definition.target_workflow_ids) = 0 OR target.flow_key = ANY(definition.target_workflow_ids))
      AND source_kind.visibility = 'project' AND target_kind.visibility = 'project'
      AND cardinality(source_kind.read_group_ids) = 0 AND cardinality(target_kind.read_group_ids) = 0
      AND project_record_audience_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
          source.attributes, source_kind.visibility_rules, NULL)
      AND project_record_audience_allows(target.tenant_id, target.project_id, target.id, target.created_by_member_id,
          target.attributes, target_kind.visibility_rules, NULL)
$$;

ALTER FUNCTION project_customer_event(text, text, text, jsonb) RENAME TO project_customer_single_project_event;

CREATE FUNCTION project_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE WHEN source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
      THEN project_cross_space_customer_event(scope_tenant, scope_project, source_type, event_payload)
      ELSE project_customer_single_project_event(scope_tenant, scope_project, source_type, event_payload) END
$$;

-- Match both current authorization epochs and the original public snapshot. The
-- edge need not still exist because historical link and unlink events are signals.
CREATE FUNCTION subscription_customer_event(scope_tenant text, scope_project text, source_type text,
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
$$;
