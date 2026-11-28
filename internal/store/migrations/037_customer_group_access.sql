-- Apply current group restrictions at commit, customer feed, and webhook delivery.
CREATE OR REPLACE FUNCTION project_customer_work_item_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE source_type
        WHEN 'work_item.created' THEN CASE WHEN NOT EXISTS (
            SELECT 1 FROM records owner
            JOIN entity_types owner_type ON (owner_type.tenant_id, owner_type.project_id, owner_type.id)
                = (owner.tenant_id, owner.project_id, owner.type_id)
            WHERE (owner.tenant_id, owner.project_id, owner.id)
                = (scope_tenant, scope_project, event_payload #>> '{data,ownerId}')
                AND owner_type.visibility = 'project' AND cardinality(owner_type.read_group_ids) = 0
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
        AND kind.visibility = 'project' AND cardinality(kind.read_group_ids) = 0 AND event_payload #>> '{resource,type}' = 'work_item'
$$;

CREATE OR REPLACE FUNCTION project_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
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
            AND source_kind.visibility = 'project' AND target_kind.visibility = 'project'
            AND cardinality(source_kind.read_group_ids) = 0 AND cardinality(target_kind.read_group_ids) = 0
            AND (definition.target_field_id IS NULL OR EXISTS (SELECT 1 FROM field_defs field
                    WHERE (field.tenant_id, field.project_id, field.type_id, field.id) =
                        (target.tenant_id, target.project_id, target.type_id, definition.target_field_id)
                        AND cardinality(field.read_role_ids) = 0 AND cardinality(field.read_group_ids) = 0))
    ) ELSE project_customer_non_link_event(scope_tenant, scope_project, source_type, event_payload) END
$$;

