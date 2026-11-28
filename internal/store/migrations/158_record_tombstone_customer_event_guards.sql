-- Recheck the live deletion state when projecting stored customer events.
-- Archive handling and subscription authorization still use the existing rules.

CREATE OR REPLACE FUNCTION project_customer_work_item_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE source_type
        WHEN 'work_item.created' THEN CASE WHEN NOT EXISTS (
            SELECT 1 FROM records owner
            JOIN entity_types owner_type ON (owner_type.tenant_id, owner_type.project_id, owner_type.id)
                = (owner.tenant_id, owner.project_id, owner.type_id)
            WHERE (owner.tenant_id, owner.project_id, owner.id)
                = (scope_tenant, scope_project, event_payload #>> '{data,ownerId}')
                AND owner.deleted_at IS NULL
                AND owner_type.visibility = 'project' AND cardinality(owner_type.read_group_ids) = 0
                AND project_record_audience_allows(owner.tenant_id, owner.project_id, owner.id,
                    owner.created_by_member_id, owner.attributes, owner_type.visibility_rules, NULL)
        ) THEN event_payload #- '{data,ownerId}' ELSE event_payload END
        WHEN 'work_item.updated' THEN CASE
            WHEN event_payload #> '{data,titleChanged}' = 'true'::jsonb OR visible_fields.ids <> '[]'::jsonb
                THEN jsonb_set(event_payload, '{data,fieldIds}', visible_fields.ids)
        END
        ELSE event_payload
    END
    FROM records r
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
    LEFT JOIN LATERAL (
        SELECT COALESCE(jsonb_agg(item.field_id ORDER BY item.position), '[]'::jsonb) AS ids
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(event_payload #> '{data,fieldIds}') = 'array'
            THEN event_payload #> '{data,fieldIds}' ELSE '[]'::jsonb END) WITH ORDINALITY AS item(field_id, position)
        JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
            = (r.tenant_id, r.project_id, r.type_id, item.field_id #>> '{}')
        WHERE source_type = 'work_item.updated' AND jsonb_typeof(item.field_id) = 'string' AND cardinality(field.read_role_ids) = 0 AND cardinality(field.read_group_ids) = 0
    ) visible_fields ON source_type = 'work_item.updated'
    WHERE (r.tenant_id, r.project_id, r.id) = (scope_tenant, scope_project, event_payload #>> '{resource,id}')
        AND r.deleted_at IS NULL
        AND kind.visibility = 'project' AND cardinality(kind.read_group_ids) = 0 AND event_payload #>> '{resource,type}' = 'work_item'
        AND project_record_audience_allows(r.tenant_id, r.project_id, r.id, r.created_by_member_id, r.attributes, kind.visibility_rules, NULL)
$$;

CREATE OR REPLACE FUNCTION project_customer_single_project_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE WHEN source_type IN ('work_item.linked', 'work_item.unlinked') THEN (
        SELECT jsonb_set(event_payload, '{data}', jsonb_build_object(
            'relationId', definition.id, 'sourceId', source.id, 'targetId', target.id))
        FROM relation_defs definition
        JOIN records source ON (source.tenant_id, source.project_id, source.type_id, source.id) =
            (definition.tenant_id, definition.project_id, definition.source_type_id, event_payload #>> '{data,sourceId}')
        JOIN records target ON (target.tenant_id, target.project_id, target.type_id, target.id) =
            (definition.tenant_id, definition.project_id, definition.target_type_id, event_payload #>> '{data,targetId}')
        JOIN entity_types source_kind ON (source_kind.tenant_id, source_kind.project_id, source_kind.id) =
            (source.tenant_id, source.project_id, source.type_id)
        JOIN entity_types target_kind ON (target_kind.tenant_id, target_kind.project_id, target_kind.id) =
            (target.tenant_id, target.project_id, target.type_id)
        WHERE (definition.tenant_id, definition.project_id, definition.id) =
            (scope_tenant, scope_project, event_payload #>> '{data,relationId}')
            AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
            AND event_payload->'project_id' = to_jsonb(scope_project)
            AND event_payload->'type' = to_jsonb(source_type)
            AND event_payload->'schema_version' = '1'::jsonb AND event_payload->>'schema_version' = '1'
            AND event_payload #> '{resource,type}' = '"record_link"'::jsonb
            AND event_payload #> '{data,relationId}' = to_jsonb(definition.id)
            AND event_payload #> '{data,sourceId}' = to_jsonb(source.id)
            AND event_payload #> '{data,targetId}' = to_jsonb(target.id)
            AND source.id <> target.id AND source.archived_at IS NULL AND target.archived_at IS NULL
            AND source.deleted_at IS NULL AND target.deleted_at IS NULL
            AND source_kind.visibility = 'project' AND target_kind.visibility = 'project'
            AND cardinality(source_kind.read_group_ids) = 0 AND cardinality(target_kind.read_group_ids) = 0
            AND project_record_audience_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
                source.attributes, source_kind.visibility_rules, NULL)
            AND project_record_audience_allows(target.tenant_id, target.project_id, target.id, target.created_by_member_id,
                target.attributes, target_kind.visibility_rules, NULL)
            AND (definition.target_field_id IS NULL OR EXISTS (SELECT 1 FROM field_defs field
                    WHERE (field.tenant_id, field.project_id, field.type_id, field.id) =
                        (target.tenant_id, target.project_id, target.type_id, definition.target_field_id)
                        AND cardinality(field.read_role_ids) = 0 AND cardinality(field.read_group_ids) = 0))
    ) ELSE project_customer_non_link_event(scope_tenant, scope_project, source_type, event_payload) END
$$;

CREATE OR REPLACE FUNCTION project_cross_space_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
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
      AND source.deleted_at IS NULL AND target.deleted_at IS NULL
      AND cross_space_definition_matches_pin(definition.source_project_id, definition.source_template_id,
          source_config.project_id, source_config.definition_project_revision, source_config.definition_template_id, source_config.space_release_revision)
      AND cross_space_definition_matches_pin(definition.target_project_id, definition.target_template_id,
          target_config.project_id, target_config.definition_project_revision, target_config.definition_template_id, target_config.space_release_revision)
      AND (definition.source_project_id IS NULL OR cross_space_project_definition_revision(
          definition.tenant_id, definition.source_space_id, definition.source_project_id) IS NOT NULL)
      AND (definition.target_project_id IS NULL OR cross_space_project_definition_revision(
          definition.tenant_id, definition.target_space_id, definition.target_project_id) IS NOT NULL)
      AND (cardinality(definition.source_workflow_ids) = 0 OR source.flow_key = ANY(definition.source_workflow_ids))
      AND (cardinality(definition.target_workflow_ids) = 0 OR target.flow_key = ANY(definition.target_workflow_ids))
      AND source_kind.visibility = 'project' AND target_kind.visibility = 'project'
      AND cardinality(source_kind.read_group_ids) = 0 AND cardinality(target_kind.read_group_ids) = 0
      AND project_record_audience_allows(source.tenant_id, source.project_id, source.id, source.created_by_member_id,
          source.attributes, source_kind.visibility_rules, NULL)
      AND project_record_audience_allows(target.tenant_id, target.project_id, target.id, target.created_by_member_id,
          target.attributes, target_kind.visibility_rules, NULL)
$$;
