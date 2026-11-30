package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

var notificationChannelContentSQL = `SELECT r.title, ` + recordDisplayCodeSQL + `,
	kind.name, COALESCE(status.name, r.status), COALESCE(active_nodes.names, ''),
	project.name, rule.name, COALESCE(fields.values, '{}'::jsonb)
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
		SELECT jsonb_object_agg(field.id, r.attributes->field.id) AS values
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		AND field.id = ANY($5::text[])
		AND cardinality(field.read_role_ids) = 0 AND cardinality(field.read_group_ids) = 0
		AND field.kind IN ('text', 'number', 'boolean', 'date', 'date_range', 'percentage', 'select', 'multi_select', 'tags')
	) fields ON true
	WHERE (run.tenant_id, run.project_id, run.source_record_id, run.id) = ($1, $2, $3, $4)
	AND run.status = 'succeeded' AND r.deleted_at IS NULL AND r.archived_at IS NULL
	AND project_scope_is_active(r.tenant_id, r.project_id)
	AND ` + automationDeadlinePublicTypeSQL + ` AND ` + recordAudienceSQL("r", "kind", "NULL")

// There is no recipient principal for an external group. Withhold restricted
// work items entirely and expand only unrestricted, directly stored fields.
// Formula and structured fields can depend on records or data outside that audience.
func renderChannelNotification(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, runID string,
	template NotificationTemplate, workItemURL string,
) (NotificationContent, error) {
	var source memberNotificationContentSource
	var raw []byte
	err := tx.QueryRowContext(ctx, notificationChannelContentSQL, tenantID, projectID, recordID,
		runID, template.fieldIDs()).Scan(&source.title, &source.number, &source.typeName,
		&source.status, &source.node, &source.projectName, &source.ruleName, &raw)
	if err != nil {
		return NotificationContent{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return NotificationContent{}, err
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
