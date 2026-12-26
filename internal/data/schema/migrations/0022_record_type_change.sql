-- aster:phase=expand
-- Filter restricted fieldIds and droppedFieldIds on work_item.type_changed
-- customer events, and allow followers to receive work_item.type_changed notices.
CREATE OR REPLACE FUNCTION project_customer_work_item_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS jsonb
    LANGUAGE sql STABLE STRICT
    AS $$
    SELECT CASE source_type
        WHEN 'work_item.created' THEN CASE WHEN NOT EXISTS (
            SELECT 1 FROM records owner
            JOIN entity_types owner_type ON (owner_type.tenant_id, owner_type.project_id, owner_type.id)
                = (owner.tenant_id, owner.project_id, owner.type_id)
            WHERE (owner.tenant_id, owner.project_id, owner.id)
                = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{data,ownerId}'))
                AND owner.deleted_at IS NULL
                AND project_public_record_allows(owner.tenant_id, owner.project_id, owner.id, owner.created_by_member_id,
                    owner.attributes, owner_type.visibility, owner_type.read_group_ids, owner_type.visibility_rules)
        ) THEN event_payload #- '{data,ownerId}' ELSE event_payload END
        WHEN 'work_item.updated' THEN CASE
            WHEN event_payload #> '{data,titleChanged}' = 'true'::jsonb OR visible_fields.ids <> '[]'::jsonb
                THEN jsonb_set(event_payload, '{data,fieldIds}', visible_fields.ids)
        END
        WHEN 'work_item.type_changed' THEN CASE WHEN prev_type_public.allowed THEN jsonb_set(
            jsonb_set(event_payload, '{data,fieldIds}', visible_fields.ids),
            '{data,droppedFieldIds}', visible_dropped_fields.ids)
        ELSE jsonb_set(
            jsonb_set(event_payload #- '{data,previousTypeId}' #- '{data,previousWorkflowId}' #- '{data,previousStatus}',
                '{data,fieldIds}', visible_fields.ids),
            '{data,droppedFieldIds}', '[]'::jsonb)
        END
        ELSE event_payload
    END
    FROM records r
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
    LEFT JOIN LATERAL (
        SELECT EXISTS (
            SELECT 1 FROM entity_types prev_kind
            WHERE (prev_kind.tenant_id, prev_kind.project_id, prev_kind.id)
                = (r.tenant_id, r.project_id, event_payload #>> '{data,previousTypeId}')
              AND project_public_record_type_allows(prev_kind.visibility, prev_kind.read_group_ids)
              AND prev_kind.visibility_rules = '[]'::jsonb
        ) AS allowed
    ) prev_type_public ON source_type = 'work_item.type_changed'
    LEFT JOIN LATERAL (
        SELECT COALESCE(jsonb_agg(item.field_id ORDER BY item.position), '[]'::jsonb) AS ids
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(event_payload #> '{data,fieldIds}') = 'array'
            THEN event_payload #> '{data,fieldIds}' ELSE '[]'::jsonb END) WITH ORDINALITY AS item(field_id, position)
        JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
            = (r.tenant_id, r.project_id, r.type_id, item.field_id #>> '{}')
        WHERE source_type IN ('work_item.updated', 'work_item.type_changed') AND jsonb_typeof(item.field_id) = 'string'
            AND project_public_field_allows(field.read_role_ids, field.read_group_ids)
    ) visible_fields ON source_type IN ('work_item.updated', 'work_item.type_changed')
    LEFT JOIN LATERAL (
        SELECT COALESCE(jsonb_agg(item.field_id ORDER BY item.position), '[]'::jsonb) AS ids
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(event_payload #> '{data,droppedFieldIds}') = 'array'
            THEN event_payload #> '{data,droppedFieldIds}' ELSE '[]'::jsonb END) WITH ORDINALITY AS item(field_id, position)
        JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id, field.id)
            = (r.tenant_id, r.project_id, event_payload #>> '{data,previousTypeId}', item.field_id #>> '{}')
        WHERE source_type = 'work_item.type_changed' AND prev_type_public.allowed
            AND jsonb_typeof(item.field_id) = 'string'
            AND project_public_field_allows(field.read_role_ids, field.read_group_ids)
    ) visible_dropped_fields ON source_type = 'work_item.type_changed'
    WHERE (r.tenant_id, r.project_id, r.id) = (scope_tenant, scope_project, parse_work_item_uuid(event_payload #>> '{resource,id}'))
        AND r.deleted_at IS NULL
        AND event_payload #>> '{resource,type}' = 'work_item'
        AND project_public_record_allows(r.tenant_id, r.project_id, r.id, r.created_by_member_id,
            r.attributes, kind.visibility, kind.read_group_ids, kind.visibility_rules)
$$;

ALTER TABLE member_follower_notifications
    DROP CONSTRAINT IF EXISTS member_follower_notifications_event_type_check,
    ADD CONSTRAINT member_follower_notifications_event_type_check CHECK (event_type IN (
        'work_item.status_changed', 'work_item.workflow_migrated', 'work_item.type_changed',
        'work_item.node_completed', 'work_item.node_returned',
        'work_item.assignees_changed', 'work_item.node_assignees_changed', 'work_item.roles_changed',
        'work_item.comment_created', 'work_item.archived', 'work_item.restored',
        'work_item.deleted', 'work_item.recovered'));
