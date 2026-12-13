package definition

const permissionGroupHistoricalAuditRelevantFieldsCTE = `, audit_relevant_fields AS (
	SELECT (SELECT array_agg(DISTINCT field_id) FROM audit_form_read_group_fields) AS form_ids,
	       (SELECT array_agg(DISTINCT field_id) FROM retired_group_grants WHERE permission = 'field_read') AS retired_ids
)`

const permissionGroupHistoricalAuditRetiredOnlyFieldsCTE = `, audit_relevant_fields AS (
	SELECT NULL::text[] AS form_ids,
	       (SELECT array_agg(DISTINCT field_id) FROM retired_group_grants WHERE permission = 'field_read') AS retired_ids
)`

// Keep at most one row per private work item event and retain only relevant
// field IDs. The exact record join supplies current type, pin and archive state.
const permissionGroupHistoricalAuditFieldCTEs = `, audit_work_item_events AS MATERIALIZED (
	SELECT item.id AS record_id, item.type_id, item.archived_at IS NOT NULL AS archived,
	       COALESCE(event.resource_revision, 0) AS record_revision, event.event_type,
	       item.flow_config_revision AS current_config_revision, item.flow_key AS current_flow_key,
	       changes.field_ids
	FROM audit_relevant_fields relevant
	CROSS JOIN audit_events event
	JOIN records item
	  ON (item.tenant_id, item.project_id, item.id) =
	     (event.tenant_id, event.project_id, parse_work_item_uuid(event.resource_id))
	CROSS JOIN LATERAL (
		SELECT array_agg(entry.value->>'fieldId') AS field_ids
		FROM jsonb_array_elements(event.private_changes) entry(value)
		WHERE jsonb_typeof(entry.value->'fieldId') = 'string'
		  AND entry.value->>'fieldId' <> ''
		  AND (entry.value->>'fieldId' = ANY(relevant.retired_ids)
		    OR (event.event_type IN ('work_item.status_changed', 'work_item.node_completed')
		      AND entry.value->>'fieldId' = ANY(relevant.form_ids)))
	) changes
	WHERE (relevant.form_ids IS NOT NULL OR relevant.retired_ids IS NOT NULL)
	  AND changes.field_ids IS NOT NULL
	  AND (event.tenant_id, event.project_id) = ($1, $2)
	  AND event.resource_type = 'work_item'
	  AND event.private_changes IS NOT NULL
), audit_retired_references AS (
	SELECT 'audit_retired_field'::text AS kind, grant_entry.config_revision, grant_entry.type_id,
	       grant_entry.field_id, grant_entry.field_name,
	       ''::text AS flow_key, ''::text AS form_id, ''::text AS form_name, grant_entry.permission,
	       count(DISTINCT event.record_id) FILTER (WHERE NOT event.archived) AS active_count,
	       count(DISTINCT event.record_id) FILTER (WHERE event.archived) AS archived_count,
	       0::bigint AS active_pinned_count, 0::bigint AS archived_pinned_count
	FROM retired_group_grants grant_entry
	JOIN audit_work_item_events event
	  ON event.type_id = grant_entry.type_id AND grant_entry.field_id = ANY(event.field_ids)
	WHERE grant_entry.permission = 'field_read'
	GROUP BY grant_entry.config_revision, grant_entry.type_id, grant_entry.field_id,
	         grant_entry.field_name, grant_entry.permission
)`
