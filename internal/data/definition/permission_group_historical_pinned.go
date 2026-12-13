package definition

// Count the actual work-item pins once before expanding each workflow's form
// snapshot. A workflow migration changes the generated flow_config_revision.
// Keep every pinned field here so retired-field references can use the same
// population before applying their own group policy.
const permissionGroupHistoricalPinnedCTEs = `WITH current_form_pins AS MATERIALIZED (
	SELECT flow_config_revision AS config_revision, type_id, flow_key,
		count(*) FILTER (WHERE archived_at IS NULL) AS active_count,
		count(*) FILTER (WHERE archived_at IS NOT NULL) AS archived_count
	FROM records
	WHERE (tenant_id,project_id)=($1,$2) AND flow_key IS NOT NULL
	GROUP BY flow_config_revision,type_id,flow_key
), pinned_form_fields AS MATERIALIZED (
	SELECT DISTINCT ON (pin.config_revision,pin.type_id,pin.flow_key,form.id,entry.field->>'id')
		pin.config_revision,pin.type_id,pin.flow_key,form.id AS form_id,
		CASE WHEN jsonb_typeof(form.definition->'name')='string' AND form.definition->>'name'<>''
			THEN form.definition->>'name' ELSE form.id END AS form_name,
		entry.field->>'id' AS field_id,
		CASE WHEN jsonb_typeof(entry.field->'name')='string' AND entry.field->>'name'<>''
			THEN entry.field->>'name' ELSE entry.field->>'id' END AS field_name,
		CASE WHEN jsonb_typeof(entry.field->'readGroupIds')='array'
			THEN entry.field->'readGroupIds' ELSE '[]'::jsonb END AS read_groups,
		CASE WHEN jsonb_typeof(entry.field->'writeGroupIds')='array'
			THEN entry.field->'writeGroupIds' ELSE '[]'::jsonb END AS write_groups,
		pin.active_count,pin.archived_count
	FROM current_form_pins pin
	JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)=
		($1,$2,pin.config_revision,pin.type_id,pin.flow_key)
	CROSS JOIN LATERAL jsonb_each(CASE WHEN jsonb_typeof(flow.snapshot->'forms')='object'
		THEN flow.snapshot->'forms' ELSE '{}'::jsonb END) AS form(id, definition)
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(form.definition->'fields')='array'
		THEN form.definition->'fields' ELSE '[]'::jsonb END) WITH ORDINALITY AS entry(field, position)
	WHERE form.id<>'' AND jsonb_typeof(entry.field->'id')='string' AND entry.field->>'id'<>''
	ORDER BY pin.config_revision,pin.type_id,pin.flow_key,form.id,entry.field->>'id',entry.position
), pinned_references AS (
	SELECT 'pinned_form'::text AS kind,field.config_revision,field.type_id,field.field_id,field.field_name,
		field.flow_key,field.form_id,field.form_name,rule.permission,field.active_count,field.archived_count,
		0::bigint AS active_pinned_count,0::bigint AS archived_pinned_count
	FROM pinned_form_fields field
	CROSS JOIN LATERAL (VALUES ('field_read'::text,field.read_groups),('field_write'::text,field.write_groups))
		AS rule(permission, group_ids)
	WHERE rule.group_ids ? $3::text
)`
