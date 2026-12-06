package definition

// Resolve group-relevant form fields first so the audit scan only keeps
// candidate field IDs. Exact current and former pins are checked separately.
const permissionGroupHistoricalAuditFormFieldsCTE = `, audit_form_read_group_fields AS MATERIALIZED (
	SELECT DISTINCT ON (flow.config_revision,flow.type_id,flow.flow_key,form.id,entry.field->>'id')
		flow.config_revision,flow.type_id,flow.flow_key,form.id AS form_id,
		CASE WHEN jsonb_typeof(form.definition->'name')='string' AND form.definition->>'name'<>''
			THEN form.definition->>'name' ELSE form.id END AS form_name,
		entry.field->>'id' AS field_id,
		CASE WHEN jsonb_typeof(entry.field->'name')='string' AND entry.field->>'name'<>''
			THEN entry.field->>'name' ELSE entry.field->>'id' END AS field_name
	FROM project_record_flows flow
	CROSS JOIN LATERAL jsonb_each(CASE WHEN jsonb_typeof(flow.snapshot->'forms')='object'
		THEN flow.snapshot->'forms' ELSE '{}'::jsonb END) AS form(id, definition)
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(form.definition->'fields')='array'
		THEN form.definition->'fields' ELSE '[]'::jsonb END) WITH ORDINALITY AS entry(field, position)
	WHERE (flow.tenant_id,flow.project_id)=($1,$2)
		AND form.id<>'' AND jsonb_typeof(entry.field->'id')='string' AND entry.field->>'id'<>''
		AND jsonb_typeof(entry.field->'readGroupIds')='array' AND (entry.field->'readGroupIds') ? $3::text
		AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(entry.field->'readGroupIds')='array'
				THEN entry.field->'readGroupIds' ELSE '[]'::jsonb END) AS group_entry(value)
			WHERE jsonb_typeof(group_entry.value) NOT IN ('string','null')
		)
	ORDER BY flow.config_revision,flow.type_id,flow.flow_key,form.id,entry.field->>'id',entry.position
)`

// Check the current and former snapshots as in recordHistoryPinnedHiddenFields.
// Resolve the first later migration once per audit event, including a migration
// whose source has no pin. Match fields before counting each record once.
const permissionGroupHistoricalAuditPinCTEs = `, audit_form_events AS MATERIALIZED (
	SELECT event.*,origin.source_config_revision,origin.type_id AS source_type_id,origin.source_workflow_id
	FROM audit_work_item_events event
	LEFT JOIN LATERAL (
		SELECT migration.source_config_revision,migration.type_id,migration.source_workflow_id
		FROM record_workflow_migrations migration
		WHERE (migration.tenant_id,migration.project_id,migration.record_id)=($1,$2,event.record_id)
			AND migration.record_revision>event.record_revision
		ORDER BY migration.record_revision LIMIT 1
	) origin ON true
	WHERE event.event_type IN ('work_item.status_changed','work_item.node_completed')
), audit_form_group_pins AS (
	SELECT DISTINCT config_revision,type_id,flow_key,field_id FROM audit_form_read_group_fields
), audit_form_pin_counts AS (
	SELECT pin.config_revision,pin.type_id,pin.flow_key,pin.field_id,
		count(DISTINCT event.record_id) FILTER (WHERE NOT event.archived) AS active_count,
		count(DISTINCT event.record_id) FILTER (WHERE event.archived) AS archived_count
	FROM audit_form_events event
	CROSS JOIN LATERAL (VALUES
		(event.current_config_revision,event.type_id,event.current_flow_key),
		(event.source_config_revision,event.source_type_id,event.source_workflow_id)
	) pins(config_revision,type_id,flow_key)
	JOIN audit_form_group_pins pin ON (pin.config_revision,pin.type_id,pin.flow_key)=
		(pins.config_revision,pins.type_id,pins.flow_key) AND pin.field_id=ANY(event.field_ids)
	GROUP BY pin.config_revision,pin.type_id,pin.flow_key,pin.field_id
), audit_pinned_references AS (
	SELECT 'audit_pinned_form'::text AS kind,field.config_revision,field.type_id,field.field_id,field.field_name,
		field.flow_key,field.form_id,field.form_name,'field_read'::text AS permission,counts.active_count,counts.archived_count,
		0::bigint AS active_pinned_count,0::bigint AS archived_pinned_count
	FROM audit_form_read_group_fields field
	JOIN audit_form_pin_counts counts USING (config_revision,type_id,flow_key,field_id)
)`
