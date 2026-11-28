-- Recycle events carry an emit-time customer snapshot. Recheck the current
-- application audience even for the deletion signal from a tombstoned row.
CREATE FUNCTION project_customer_record_recycle_event(scope_tenant text, scope_project text,
    source_type text, event_payload jsonb, capturing boolean)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT event_payload
    FROM records r
    JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
    WHERE (r.tenant_id, r.project_id, r.id) = (scope_tenant, scope_project, event_payload #>> '{resource,id}')
      AND (source_type = 'work_item.deleted' OR (source_type = 'work_item.recovered' AND r.deleted_at IS NULL))
      AND event_payload->'tenant_id' = to_jsonb(scope_tenant)
      AND event_payload->'project_id' = to_jsonb(scope_project)
      AND event_payload->'type' = to_jsonb(source_type)
      AND event_payload->'schema_version' = '1'::jsonb
      AND event_payload #> '{resource,type}' = '"work_item"'::jsonb
      AND jsonb_typeof(event_payload #> '{resource,revision}') = 'number'
      AND event_payload #> '{resource,revision}' BETWEEN '1'::jsonb AND to_jsonb(r.revision)
      AND (NOT capturing OR (event_payload #> '{resource,revision}' = to_jsonb(r.revision)
        AND CASE source_type
            WHEN 'work_item.deleted' THEN r.deleted_at = (event_payload #>> '{data,deletedAt}')::timestamptz
            WHEN 'work_item.recovered' THEN r.recovered_revision = r.revision
            ELSE false
        END))
      AND kind.visibility = 'project' AND cardinality(kind.read_group_ids) = 0
      AND project_record_audience_allows(r.tenant_id, r.project_id, r.id, r.created_by_member_id,
          r.attributes, kind.visibility_rules, NULL)
$$;

CREATE OR REPLACE FUNCTION project_customer_event(scope_tenant text, scope_project text, source_type text, event_payload jsonb)
RETURNS jsonb LANGUAGE sql STABLE RETURNS NULL ON NULL INPUT AS $$
    SELECT CASE WHEN source_type IN ('work_item.deleted', 'work_item.recovered')
        THEN project_customer_record_recycle_event(scope_tenant, scope_project, source_type, event_payload, false)
        WHEN source_type IN ('work_item.cross_space_linked', 'work_item.cross_space_unlinked')
        THEN project_cross_space_customer_event(scope_tenant, scope_project, source_type, event_payload)
        ELSE project_customer_single_project_event(scope_tenant, scope_project, source_type, event_payload) END
$$;
