package definition

// Match effectiveRecordFieldAccessQuery's latest-snapshot fallback before
// filtering grants. These counts cover retained values and currently pinned forms.
// The optional audit query reuses the same grants for private historical changes.
const permissionGroupHistoricalRetiredCTEs = `, last_retired_field_policies AS MATERIALIZED (
	SELECT DISTINCT ON (item_type.definition->>'id', field.definition->>'id')
		config.revision AS config_revision, item_type.definition->>'id' AS type_id, field.definition->>'id' AS field_id,
		CASE WHEN jsonb_typeof(field.definition->'name')='string' AND field.definition->>'name'<>''
			THEN field.definition->>'name' ELSE field.definition->>'id' END AS field_name,
		field.definition->'readGroupIds' AS read_groups, field.definition->'writeGroupIds' AS write_groups
	FROM project_config_revisions config
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(config.snapshot->'types')='array'
		THEN config.snapshot->'types' ELSE '[]'::jsonb END) item_type(definition)
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(item_type.definition->'fields')='array'
		THEN item_type.definition->'fields' ELSE '[]'::jsonb END) field(definition)
	WHERE (config.tenant_id,config.project_id)=($1,$2) AND item_type.definition->>'id' IS NOT NULL AND field.definition->>'id' IS NOT NULL
	AND NOT EXISTS (SELECT 1 FROM field_defs active
		WHERE (active.tenant_id,active.project_id,active.type_id,active.id)=($1,$2,item_type.definition->>'id',field.definition->>'id'))
	ORDER BY item_type.definition->>'id', field.definition->>'id', config.revision DESC
), retired_group_grants AS MATERIALIZED (
	SELECT field.config_revision,field.type_id,field.field_id,field.field_name,grant_entry.permission
	FROM last_retired_field_policies field
	CROSS JOIN LATERAL (VALUES ('field_read'::text,field.read_groups), ('field_write'::text,field.write_groups)) grant_entry(permission,groups)
	WHERE jsonb_typeof(grant_entry.groups)='array' AND grant_entry.groups @> jsonb_build_array($3::text)
	AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(grant_entry.groups)='array'
		THEN grant_entry.groups ELSE '[]'::jsonb END) group_item(value)
		WHERE jsonb_typeof(group_item.value) NOT IN ('string','null'))
), retired_referenced_fields AS (
	SELECT DISTINCT type_id,field_id FROM retired_group_grants
), retired_value_counts AS (
	SELECT field.type_id, field.field_id,
		count(*) FILTER (WHERE item.archived_at IS NULL) AS active_count,
		count(*) FILTER (WHERE item.archived_at IS NOT NULL) AS archived_count
	FROM retired_referenced_fields field JOIN records item ON (item.tenant_id,item.project_id,item.type_id)=($1,$2,field.type_id)
		AND item.attributes ? field.field_id
	GROUP BY field.type_id,field.field_id
), retired_field_pins AS (
	SELECT pin.type_id,pin.field_id,pin.config_revision,pin.flow_key,
		max(pin.active_count) AS active_count,max(pin.archived_count) AS archived_count
	FROM pinned_form_fields pin JOIN retired_referenced_fields field USING (type_id,field_id)
	GROUP BY pin.type_id,pin.field_id,pin.config_revision,pin.flow_key
), retired_pinned_counts AS (
	SELECT type_id,field_id,sum(active_count)::bigint AS active_pinned_count,sum(archived_count)::bigint AS archived_pinned_count
	FROM retired_field_pins GROUP BY type_id,field_id
), retired_references AS (
	SELECT 'retired_field'::text AS kind,grant_entry.config_revision,grant_entry.type_id,grant_entry.field_id,grant_entry.field_name,
		''::text AS flow_key,''::text AS form_id,''::text AS form_name,grant_entry.permission,
		COALESCE(value_counts.active_count,0) AS active_count,COALESCE(value_counts.archived_count,0) AS archived_count,
		COALESCE(pin_counts.active_pinned_count,0) AS active_pinned_count,COALESCE(pin_counts.archived_pinned_count,0) AS archived_pinned_count
	FROM retired_group_grants grant_entry
	LEFT JOIN retired_value_counts value_counts USING (type_id,field_id)
	LEFT JOIN retired_pinned_counts pin_counts USING (type_id,field_id)
	WHERE COALESCE(value_counts.active_count,0)>0 OR COALESCE(value_counts.archived_count,0)>0
		OR COALESCE(pin_counts.active_pinned_count,0)>0 OR COALESCE(pin_counts.archived_pinned_count,0)>0
)`
