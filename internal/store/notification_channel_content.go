package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"ones.local/backend/internal/authz"

	"ones.local/backend/internal/authzsql"
)

var notificationChannelContentSQL = `SELECT r.title, ` + recordDisplayCodeSQL + `,
	kind.name, COALESCE(status.name, r.status), COALESCE(active_nodes.names, ''),
	project.name, rule.name, r.type_id, COALESCE(fields.values, '{}'::jsonb), COALESCE(fields.formula_ids,'[]'::jsonb)
	FROM automation_runs run
	JOIN records r ON (r.tenant_id, r.project_id, r.id) = (run.tenant_id, run.project_id, run.source_record_id)
	JOIN projects project ON (project.tenant_id, project.id) = (r.tenant_id, r.project_id)
	JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
	JOIN automation_rule_revisions rule
		ON (rule.tenant_id, rule.project_id, rule.rule_id, rule.revision) =
		(run.tenant_id, run.project_id, run.rule_id, run.rule_revision)
	LEFT JOIN project_record_flows flow
		ON (flow.tenant_id, flow.project_id, flow.type_id, flow.config_revision, flow.flow_key) =
		(r.tenant_id, r.project_id, r.type_id, r.flow_config_revision, r.flow_key)
	LEFT JOIN LATERAL (
		SELECT entry.item->>'name' AS name FROM jsonb_array_elements(flow.snapshot->'statuses') entry(item)
		WHERE entry.item->>'id' = r.status
	) status ON true
	LEFT JOIN LATERAL (
		SELECT string_agg(CASE WHEN entry.item->>'restricted' = 'true'
			THEN '***' ELSE entry.item->>'name' END, '、' ORDER BY entry.ordinal) AS names
		FROM jsonb_array_elements(flow.snapshot#>'{nodeFlow,nodes}') WITH ORDINALITY entry(item, ordinal)
		JOIN record_node_attempts attempt
			ON (attempt.tenant_id, attempt.project_id, attempt.record_id, attempt.current_node_id) =
			(r.tenant_id, r.project_id, r.id, entry.item->>'id')
		WHERE attempt.snapshot->>'state' = 'active'
	) active_nodes ON true
	LEFT JOIN LATERAL (
		SELECT jsonb_object_agg(field.id, r.attributes->field.id) FILTER (WHERE field.kind IN
			('text', 'number', 'boolean', 'date', 'date_range', 'percentage', 'select', 'multi_select', 'tags')) AS values,
			jsonb_agg(field.id) FILTER (WHERE field.kind='formula') AS formula_ids
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		AND field.id = ANY($5::text[])
		AND project_public_field_allows(field.read_role_ids, field.read_group_ids)
	) fields ON true
	WHERE (run.tenant_id, run.project_id, run.source_record_id, run.id) = ($1, $2, $3, $4)
	AND run.status = 'succeeded' AND ` + authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active) + `
	AND project_scope_is_active(r.tenant_id, r.project_id)
	AND ` + authzsql.PublicAudience(authzsql.Table("r"), authzsql.Table("kind"))

// There is no recipient principal for an external group. Withhold restricted
// work items entirely. Explicitly requested descendant formulas use the same
// project-public eligibility checks and traversal as public metrics.
func renderChannelNotification(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, runID string,
	audience authz.ProjectPublicAudience, template NotificationTemplate, workItemURL string,
) (NotificationContent, error) {
	if !audience.Allows(tenantID, projectID) {
		return NotificationContent{}, sql.ErrNoRows
	}
	var source memberNotificationContentSource
	var typeID string
	var raw, rawFormulas []byte
	err := tx.QueryRowContext(ctx, notificationChannelContentSQL, tenantID, projectID, recordID,
		runID, template.fieldIDs()).Scan(&source.title, &source.number, &source.typeName,
		&source.status, &source.node, &source.projectName, &source.ruleName, &typeID, &raw, &rawFormulas)
	if err != nil {
		return NotificationContent{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return NotificationContent{}, err
	}
	var formulas []string
	if err := json.Unmarshal(rawFormulas, &formulas); err != nil {
		return NotificationContent{}, err
	}
	if len(formulas) > 0 {
		computed, err := readNotificationChannelFormulas(ctx, tx, tenantID, projectID, recordID, typeID, formulas)
		if err != nil {
			return NotificationContent{}, err
		}
		maps.Copy(fields, computed)
	}
	publicValues := make(map[string]string, len(fields))
	for id, value := range fields {
		publicValues[id] = notificationFieldText(value)
	}
	source.actorName = notificationMaskedValue
	content, err := template.render(func(ref string) string {
		return source.resolve(ref, publicValues)
	}, &NotificationLink{ProjectID: projectID, WorkItemID: recordID, URL: workItemURL})
	if err == nil && strings.TrimSpace(content.Title) == "" {
		content.Title = source.title
	}
	return content, err
}

func readNotificationChannelFormulas(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, typeID string,
	requested []string,
) (map[string]json.RawMessage, error) {
	fields, proofs, err := loadPublicFormulaFieldProofs(ctx, tx, tenantID, projectID, typeID, requested)
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool)
	eligible := make([]string, 0, len(proofs))
	for id, proof := range proofs {
		if !proof.rollups {
			continue
		}
		eligible = append(eligible, id)
		for field := range proof.fields {
			if field.TypeID == typeID {
				readable[field.FieldID] = true
			}
		}
	}
	if len(eligible) == 0 {
		return nil, nil
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT jsonb_object_agg(field.key, field.value)
		FROM jsonb_each(r.attributes) field WHERE field.key=ANY($5::text[])), '{}'::jsonb)
		FROM records r WHERE (r.tenant_id,r.project_id,r.id,r.type_id)=($1,$2,$3,$4)
		AND `+authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active), tenantID, projectID, recordID, typeID,
		slices.Collect(maps.Keys(readable))).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	access := newRecordAccess(tx, Principal{TenantID: tenantID}, projectID)
	access.publicMetricRead = true
	row := recordFormulaProjectionRow{id: recordID, typeID: typeID, values: values, readable: readable}
	if err := access.projectFormulaRows(ctx, []recordFormulaProjectionRow{row}, map[string][]Field{typeID: fields}, &eligible, false); err != nil {
		return nil, err
	}
	return values, nil
}
