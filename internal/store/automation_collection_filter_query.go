package store

// Apply the rule's typed filters to one item from the bounded worker page or
// preview. The supplied expressions are placeholders for validated inputs.
func automationCollectionFiltersMatchSQL(filters, anchorDate, timeZone string) string {
	firstDate := `(` + anchorDate + ` + (predicate->>'fromDays')::integer)`
	lastDate := `(` + anchorDate + ` + (predicate->>'toDays')::integer)`
	return `NOT EXISTS (
	SELECT 1 FROM jsonb_array_elements(NULLIF(` + filters + `, 'null'::jsonb)) predicate
	WHERE (CASE
		WHEN predicate->>'kind' IN ('status','status_category') THEN ` + automationCollectionStatusMatchSQL + `
		WHEN predicate->>'kind' IN ('active_node','workflow_node') THEN ` + automationCollectionNodeMatchSQL(
		`predicate->'nodeIds' ? (definition->>'id')`, `
			(predicate->>'kind' = 'workflow_node' OR (
				item.status <> (pinned.snapshot #>> '{nodeFlow,completedStatusId}')
				AND EXISTS (SELECT 1 FROM record_node_attempts attempt
					WHERE `+automationCollectionCurrentNodeAttemptSQL+` AND attempt.snapshot->>'state' = 'active')
			))`) + `
		WHEN predicate->>'kind' = 'date_window' THEN CASE predicate->>'source'
			WHEN 'planned_start_date' THEN item.planned_start_date BETWEEN ` + firstDate + ` AND ` + lastDate + `
			WHEN 'planned_due_date' THEN item.planned_due_date BETWEEN ` + firstDate + ` AND ` + lastDate + `
			WHEN 'date_field' THEN EXISTS (
				SELECT 1 FROM field_defs field JOIN automation_record_date_values date_value
					ON (date_value.tenant_id,date_value.project_id,date_value.type_id,date_value.field_id) =
					(field.tenant_id,field.project_id,field.type_id,field.id)
				WHERE (field.tenant_id,field.project_id,field.type_id,field.id) =
					(item.tenant_id,item.project_id,item.type_id,predicate->>'fieldId')
				AND date_value.record_id = item.id AND ` + automationDeadlinePublicDateFieldSQL + `
				AND date_value.value_date BETWEEN ` + firstDate + ` AND ` + lastDate + `)
			WHEN 'node_planned_start_date' THEN ` + automationCollectionNodePlanDateSQL("start_date", firstDate, lastDate) + `
			WHEN 'node_planned_due_date' THEN ` + automationCollectionNodePlanDateSQL("due_date", firstDate, lastDate) + `
			WHEN 'node_completed_date' THEN ` + automationCollectionNodeMatchSQL(
		`definition->>'id' = predicate->>'nodeId'`, `
				EXISTS (SELECT 1 FROM record_node_attempts attempt
					CROSS JOIN LATERAL (SELECT attempt.snapshot->>'closedAt' AS raw) completion
					WHERE `+automationCollectionCurrentNodeAttemptSQL+` AND attempt.snapshot->>'state' = 'completed'
					AND (CASE WHEN completion.raw COLLATE "C" ~
						'^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$'
						AND pg_catalog.pg_input_is_valid(completion.raw, 'pg_catalog.timestamptz')
						THEN (regexp_replace(completion.raw, '[.][0-9]+', '')::timestamptz AT TIME ZONE `+timeZone+`)::date END)
					BETWEEN `+firstDate+` AND `+lastDate+`)`) + `
			ELSE false END
		ELSE false END) IS NOT TRUE)`
}

func automationCollectionNodePlanDateSQL(column, firstDate, lastDate string) string {
	return automationCollectionNodeMatchSQL(`definition->>'id' = predicate->>'nodeId'`, `
		EXISTS (SELECT 1 FROM automation_record_node_dates plan WHERE `+automationDeadlineNodePinSQL+`
			AND plan.node_id = definition->>'id' AND plan.`+column+` BETWEEN `+firstDate+` AND `+lastDate+`)`)
}

// A status must exist in the exact record workflow (or legacy pinned type
// workflow) even for a negative predicate.
const automationCollectionStatusMatchSQL = `EXISTS (
	SELECT 1 FROM (SELECT 1) base
	LEFT JOIN project_record_flows pinned ON ` + automationDwellPinnedFlowSQL + `
	` + automationDwellStatusDefinitionsSQL + `
	CROSS JOIN LATERAL (SELECT CASE
		WHEN status_definition.is_legacy_default THEN
			'[{"id":"todo","category":"todo"},{"id":"in_progress","category":"in_progress"},{"id":"done","category":"done"}]'::jsonb
		WHEN jsonb_typeof(status_definition.statuses) = 'array' THEN status_definition.statuses
		ELSE '[]'::jsonb END AS statuses) available
	CROSS JOIN LATERAL jsonb_array_elements(available.statuses) entry
	CROSS JOIN LATERAL (SELECT CASE
		WHEN predicate->>'kind' = 'status' THEN predicate->'statusIds' ? (entry->>'id')
		ELSE predicate->'categories' ? (entry->>'category') END AS is_member) selected
	WHERE entry->>'id' = item.status
	AND (CASE WHEN predicate->>'kind' = 'status' THEN item.flow_key IS NOT DISTINCT FROM (predicate->>'workflowId')
		ELSE entry->>'category' IN ('todo','in_progress','done') END)
	AND (predicate->>'kind' <> 'status' OR predicate->>'operator' <> 'not_in' OR NOT EXISTS (
		SELECT 1 FROM jsonb_array_elements_text(predicate->'statusIds') chosen(id)
		WHERE NOT (available.statuses @> jsonb_build_array(jsonb_build_object('id',chosen.id)))))
	AND CASE predicate->>'operator' WHEN 'in' THEN selected.is_member WHEN 'not_in' THEN NOT selected.is_member ELSE false END)`

// Workflow membership comes from the record's pinned graph. Current node
// identity excludes superseded and invalidated attempts.
func automationCollectionNodeMatchSQL(selector, state string) string {
	return `EXISTS (SELECT 1 FROM project_record_flows pinned
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(pinned.snapshot #> '{nodeFlow,nodes}') = 'array'
			THEN pinned.snapshot #> '{nodeFlow,nodes}' ELSE '[]'::jsonb END) definition
		WHERE ` + automationDwellPinnedFlowSQL + ` AND item.flow_key = predicate->>'workflowId'
		AND (` + selector + `) AND (` + state + `))`
}

const automationCollectionCurrentNodeAttemptSQL = `(attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id) =
	(item.tenant_id,item.project_id,item.id,definition->>'id') AND attempt.node_id = definition->>'id'`
