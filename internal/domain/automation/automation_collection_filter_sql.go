package automation

// automationCollectionFilterPredicateSQL applies typed filters to an item from
// the preview sample or a worker page using the bound collection inputs.
const automationCollectionFilterPredicateSQL = `NOT EXISTS (
	SELECT 1 FROM jsonb_array_elements(NULLIF(collection_input.filters, 'null'::jsonb)) predicate
	WHERE (CASE
		WHEN predicate->>'kind' IN ('status','status_category') THEN EXISTS (
	SELECT 1 FROM project_record_flows pinned
	CROSS JOIN LATERAL jsonb_array_elements(pinned.snapshot->'statuses') entry
	CROSS JOIN LATERAL (SELECT CASE
		WHEN predicate->>'kind' = 'status' THEN predicate->'statusIds' ? (entry->>'id')
		ELSE predicate->'categories' ? (entry->>'category') END AS is_member) selected
	WHERE (pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
	(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key) AND entry->>'id' = item.status
	AND (CASE WHEN predicate->>'kind' = 'status' THEN item.flow_key = COALESCE(predicate->>'workflowId', '')
		ELSE entry->>'category' IN ('todo','in_progress','done') END)
	AND (predicate->>'kind' <> 'status' OR predicate->>'operator' <> 'not_in' OR NOT EXISTS (
		SELECT 1 FROM jsonb_array_elements_text(predicate->'statusIds') chosen(id)
		WHERE NOT (pinned.snapshot->'statuses' @> jsonb_build_array(jsonb_build_object('id',chosen.id)))))
	AND CASE predicate->>'operator' WHEN 'in' THEN selected.is_member WHEN 'not_in' THEN NOT selected.is_member ELSE false END)
		WHEN predicate->>'kind' IN ('active_node','workflow_node') THEN EXISTS (SELECT 1 FROM project_record_flows pinned
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(pinned.snapshot #> '{nodeFlow,nodes}') = 'array'
			THEN pinned.snapshot #> '{nodeFlow,nodes}' ELSE '[]'::jsonb END) definition
		WHERE (pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
	(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key) AND item.flow_key = predicate->>'workflowId'
		AND (predicate->'nodeIds' ? (definition->>'id')) AND (
			(predicate->>'kind' = 'workflow_node' OR (
				item.status <> (pinned.snapshot #>> '{nodeFlow,completedStatusId}')
				AND EXISTS (SELECT 1 FROM record_node_attempts attempt
					WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id) =
	(item.tenant_id,item.project_id,item.id,definition->>'id') AND attempt.node_id = definition->>'id' AND attempt.snapshot->>'state' = 'active')
			))))
		WHEN predicate->>'kind' = 'date_window' THEN CASE predicate->>'source'
			WHEN 'planned_start_date' THEN item.planned_start_date BETWEEN (collection_input.anchor_date + (predicate->>'fromDays')::integer) AND (collection_input.anchor_date + (predicate->>'toDays')::integer)
			WHEN 'planned_due_date' THEN item.planned_due_date BETWEEN (collection_input.anchor_date + (predicate->>'fromDays')::integer) AND (collection_input.anchor_date + (predicate->>'toDays')::integer)
			WHEN 'date_field' THEN EXISTS (
				SELECT 1 FROM field_defs field JOIN automation_record_date_values date_value
					ON (date_value.tenant_id,date_value.project_id,date_value.type_id,date_value.field_id) =
					(field.tenant_id,field.project_id,field.type_id,field.id)
				WHERE (field.tenant_id,field.project_id,field.type_id,field.id) =
					(item.tenant_id,item.project_id,item.type_id,predicate->>'fieldId')
				AND date_value.record_id = item.id AND field.kind = 'date' AND project_public_field_allows(field.read_role_ids, field.read_group_ids)
				AND date_value.value_date BETWEEN (collection_input.anchor_date + (predicate->>'fromDays')::integer) AND (collection_input.anchor_date + (predicate->>'toDays')::integer))
			WHEN 'node_planned_start_date' THEN EXISTS (SELECT 1 FROM project_record_flows pinned
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(pinned.snapshot #> '{nodeFlow,nodes}') = 'array'
			THEN pinned.snapshot #> '{nodeFlow,nodes}' ELSE '[]'::jsonb END) definition
		WHERE (pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
	(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key) AND item.flow_key = predicate->>'workflowId'
		AND (definition->>'id' = predicate->>'nodeId') AND (
		EXISTS (SELECT 1 FROM automation_record_node_dates plan WHERE (item.tenant_id, item.project_id, item.id, item.flow_key, item.flow_config_revision) =
	(plan.tenant_id, plan.project_id, plan.record_id, plan.flow_key, plan.flow_config_revision)
			AND plan.node_id = definition->>'id' AND plan.start_date BETWEEN (collection_input.anchor_date + (predicate->>'fromDays')::integer) AND (collection_input.anchor_date + (predicate->>'toDays')::integer))))
			WHEN 'node_planned_due_date' THEN EXISTS (SELECT 1 FROM project_record_flows pinned
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(pinned.snapshot #> '{nodeFlow,nodes}') = 'array'
			THEN pinned.snapshot #> '{nodeFlow,nodes}' ELSE '[]'::jsonb END) definition
		WHERE (pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
	(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key) AND item.flow_key = predicate->>'workflowId'
		AND (definition->>'id' = predicate->>'nodeId') AND (
		EXISTS (SELECT 1 FROM automation_record_node_dates plan WHERE (item.tenant_id, item.project_id, item.id, item.flow_key, item.flow_config_revision) =
	(plan.tenant_id, plan.project_id, plan.record_id, plan.flow_key, plan.flow_config_revision)
			AND plan.node_id = definition->>'id' AND plan.due_date BETWEEN (collection_input.anchor_date + (predicate->>'fromDays')::integer) AND (collection_input.anchor_date + (predicate->>'toDays')::integer))))
			WHEN 'node_completed_date' THEN EXISTS (SELECT 1 FROM project_record_flows pinned
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(pinned.snapshot #> '{nodeFlow,nodes}') = 'array'
			THEN pinned.snapshot #> '{nodeFlow,nodes}' ELSE '[]'::jsonb END) definition
		WHERE (pinned.tenant_id, pinned.project_id, pinned.config_revision, pinned.type_id, pinned.flow_key) =
	(item.tenant_id, item.project_id, item.flow_config_revision, item.type_id, item.flow_key) AND item.flow_key = predicate->>'workflowId'
		AND (definition->>'id' = predicate->>'nodeId') AND (
				EXISTS (SELECT 1 FROM record_node_attempts attempt
					CROSS JOIN LATERAL (SELECT attempt.snapshot->>'closedAt' AS raw) completion
					WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id) =
	(item.tenant_id,item.project_id,item.id,definition->>'id') AND attempt.node_id = definition->>'id' AND attempt.snapshot->>'state' = 'completed'
					AND (CASE WHEN completion.raw COLLATE "C" ~
						'^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$'
						AND pg_catalog.pg_input_is_valid(completion.raw, 'pg_catalog.timestamptz')
						THEN (regexp_replace(completion.raw, '[.][0-9]+', '')::timestamptz AT TIME ZONE collection_input.time_zone)::date END)
					BETWEEN (collection_input.anchor_date + (predicate->>'fromDays')::integer) AND (collection_input.anchor_date + (predicate->>'toDays')::integer))))
			ELSE false END
		ELSE false END) IS NOT TRUE)`
