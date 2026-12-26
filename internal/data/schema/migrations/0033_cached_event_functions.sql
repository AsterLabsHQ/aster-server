-- aster:phase=expand
-- PL/pgSQL can reuse query plans across events in a batch.
CREATE OR REPLACE FUNCTION project_configuration_audit_allows(event_type text, resource_type text) RETURNS boolean
    LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE
    SET search_path TO 'pg_catalog'
    AS $$
BEGIN
    RETURN (event_type, resource_type) IN (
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
    );
END;
$$;

CREATE OR REPLACE FUNCTION project_customer_work_item_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb) RETURNS jsonb
    LANGUAGE plpgsql STABLE STRICT
    AS $$
BEGIN
    RETURN (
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
    );
END;
$$;
