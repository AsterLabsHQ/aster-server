-- An absent value, JSON null, or an empty string is empty. A missing value
-- never matches inequality. All grants in a matched rule are conjunctive.
CREATE FUNCTION project_record_visibility_condition(attributes jsonb, condition jsonb)
RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE condition->>'operator'
        WHEN 'is_empty' THEN empty
        WHEN 'is_not_empty' THEN NOT empty
        WHEN 'equals' THEN NOT empty AND COALESCE(value = condition->'value', false)
        WHEN 'not_equals' THEN NOT empty AND COALESCE(value <> condition->'value', false)
        ELSE false
    END
    FROM (SELECT attributes->(condition->>'fieldId') AS value) AS operand
    CROSS JOIN LATERAL (SELECT value IS NULL OR value IN ('null'::jsonb, '""'::jsonb) AS empty) AS operand_state
$$;

CREATE FUNCTION project_record_visibility_rule_matches(attributes jsonb, rule jsonb)
RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT COALESCE(CASE rule->>'match'
        WHEN 'all' THEN bool_and(project_record_visibility_condition(attributes, condition))
        WHEN 'any' THEN bool_or(project_record_visibility_condition(attributes, condition))
    END, true)
    FROM jsonb_array_elements(rule->'conditions') AS conditions(condition)
$$;

CREATE FUNCTION project_record_is_participant(scope_tenant text, scope_project text, scope_record_id text,
    creator text, viewer text)
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT NULLIF(viewer, '') IS NOT NULL AND (
        COALESCE(creator = viewer, false)
        OR EXISTS (SELECT 1 FROM record_assignees a
            WHERE (a.tenant_id, a.project_id, a.record_id, a.member_id) = (scope_tenant, scope_project, scope_record_id, viewer))
        OR EXISTS (SELECT 1 FROM record_role_assignments a
            WHERE (a.tenant_id, a.project_id, a.record_id, a.member_id) = (scope_tenant, scope_project, scope_record_id, viewer))
    )
$$;

CREATE FUNCTION project_record_audience_allows(scope_tenant text, scope_project text, record_id text,
    creator text, attributes jsonb, audience_rules jsonb, viewer text)
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT audience_rules = '[]'::jsonb OR NOT EXISTS (
        SELECT 1 FROM jsonb_array_elements(audience_rules) AS rules(rule)
        WHERE project_record_visibility_rule_matches(attributes, rule)
        AND (NULLIF(viewer, '') IS NULL
            OR (rule->'participants' = 'true'::jsonb
                AND NOT project_record_is_participant(scope_tenant, scope_project, record_id, creator, viewer))
            OR (jsonb_array_length(COALESCE(rule->'groupIds', '[]'::jsonb)) > 0 AND NOT EXISTS (
                SELECT 1 FROM tenant_permission_groups g
                JOIN tenant_permission_group_members roster
                    ON (roster.tenant_id, roster.group_id) = (g.tenant_id, g.id)
                JOIN tenant_members member
                    ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
                WHERE g.tenant_id = scope_tenant AND g.active AND member.disabled_at IS NULL
                    AND roster.member_id = viewer AND rule->'groupIds' ? g.id
            )))
    )
$$;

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
        AND kind.visibility = 'project' AND cardinality(kind.read_group_ids) = 0 AND event_payload #>> '{resource,type}' = 'work_item'
        AND project_record_audience_allows(r.tenant_id, r.project_id, r.id, r.created_by_member_id, r.attributes, kind.visibility_rules, NULL)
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
