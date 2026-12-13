package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const recordDisplayCodeSQL = `COALESCE((
	SELECT series.prefix || '-' || r.record_number::text
	FROM project_record_number_series series
	WHERE (series.tenant_id, series.project_id, series.id) = (r.tenant_id, r.project_id, r.number_series_id)
), '')`

const notificationChannelContentSQL = `SELECT r.title, ` + recordDisplayCodeSQL + `,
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
	AND run.status = 'succeeded' AND project_scope_is_active(r.tenant_id, r.project_id)`

// There is no recipient principal for an external group. Withhold restricted
// work items entirely. Explicitly requested descendant formulas use the same
// project-public eligibility checks and traversal as public metrics.
func (s *Service) renderChannelNotification(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, runID string,
	audience authz.ProjectPublicAudience, template notificationmodel.NotificationTemplate, workItemURL string,
) (notificationbiz.NotificationContent, error) {
	if !audience.Allows(tenantID, projectID) {
		return notificationbiz.NotificationContent{}, sql.ErrNoRows
	}
	var source channelContentSource
	var typeID string
	var raw, rawFormulas []byte
	statement := notificationChannelContentSQL + " AND " + authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active) +
		" AND " + authzsql.PublicAudience(authzsql.Table("r"), authzsql.Table("kind"))
	err := tx.QueryRowContext(ctx, statement, tenantID, projectID, recordID,
		runID, template.FieldIDs()).Scan(&source.title, &source.number, &source.typeName,
		&source.status, &source.node, &source.projectName, &source.ruleName, &typeID, &raw, &rawFormulas)
	if err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	var formulas []string
	if err := json.Unmarshal(rawFormulas, &formulas); err != nil {
		return notificationbiz.NotificationContent{}, err
	}
	if len(formulas) > 0 {
		computed, err := s.collaborators.ReadPublicFormulas(ctx, tx, tenantID, projectID, recordID, typeID, formulas)
		if err != nil {
			return notificationbiz.NotificationContent{}, err
		}
		maps.Copy(fields, computed)
	}
	publicValues := make(map[string]string, len(fields))
	for id, value := range fields {
		publicValues[id] = notificationmodel.FieldText(value)
	}
	content, err := template.Render(func(ref string) string {
		return source.resolve(ref, publicValues)
	}, &NotificationLink{ProjectID: projectID, WorkItemID: recordID, URL: workItemURL})
	if err == nil && strings.TrimSpace(content.Title) == "" {
		content.Title = source.title
	}
	return content, err
}

type channelContentSource struct {
	title, number, typeName, status, node, projectName, ruleName string
}

func (source channelContentSource) resolve(ref string, fields map[string]string) string {
	switch ref {
	case "workItem.title":
		return source.title
	case "workItem.number":
		return source.number
	case "workItem.type":
		return source.typeName
	case "workItem.status":
		return source.status
	case "node":
		return source.node
	case "project.name":
		return source.projectName
	case "rule.name":
		return source.ruleName
	case "triggerActor":
		return "***"
	default:
		if field, referenced := strings.CutPrefix(ref, "field."); referenced {
			if value, exists := fields[field]; exists {
				return value
			}
		}
		return "***"
	}
}
