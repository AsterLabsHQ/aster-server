package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
)

type notificationRecordReference struct {
	projectID string
	recordID  string
}

type memberNotificationContentSource struct {
	id             string
	template       NotificationTemplate
	record         notificationRecordReference
	title          string
	number         string
	typeName       string
	status         string
	node           string
	nodeID         string
	nodeAttempt    int
	projectName    string
	ruleName       string
	actorName      string
	role           string
	restrictedNode *ProjectWorkflowNode
}

var memberNotificationContentQuery = `SELECT notification.id, automation.notification_template,
	r.project_id, r.id, r.title, ` + recordDisplayCodeSQL + `,
	COALESCE(record_kind.name, r.type_id), COALESCE(status.item->>'name', r.status),
	COALESCE(CASE WHEN automation.source_node_id IS NOT NULL THEN
		CASE WHEN (r.flow_key, r.flow_config_revision) IS DISTINCT FROM
			(automation.source_flow_key, automation.source_flow_config_revision) OR source_node.item IS NULL
			OR (COALESCE(source_node.item->>'restricted', 'false') = 'true' AND recipient.role <> 'admin')
			THEN '***' ELSE source_node.item->>'name' END
		ELSE active_nodes.names END, ''),
	COALESCE(CASE WHEN source_node.item IS NOT NULL
		AND (r.flow_key, r.flow_config_revision) = (automation.source_flow_key, automation.source_flow_config_revision)
		THEN automation.source_node_id END, ''),
	COALESCE(automation.source_node_attempt, 0),
	notification_project.name, rule_revision.name,
	COALESCE(op_member.name, op_user.nickname, op_user.name, op_app.name, ''), recipient.role,
	CASE WHEN source_node.item->>'restricted' = 'true' AND recipient.role <> 'admin'
		AND (r.flow_key, r.flow_config_revision) = (automation.source_flow_key, automation.source_flow_config_revision)
		THEN source_node.item END
	` + memberNotificationFrom + `
	JOIN automation_rule_revisions rule_revision ON (rule_revision.tenant_id, rule_revision.project_id, rule_revision.rule_id, rule_revision.revision) =
		(run.tenant_id, run.project_id, run.rule_id, run.rule_revision)
	LEFT JOIN entity_types record_kind ON (record_kind.tenant_id, record_kind.project_id, record_kind.id) =
		(r.tenant_id, r.project_id, r.type_id)
	LEFT JOIN project_record_flows current_flow ON
		(current_flow.tenant_id, current_flow.project_id, current_flow.type_id, current_flow.config_revision, current_flow.flow_key) =
		(r.tenant_id, r.project_id, r.type_id, r.flow_config_revision, r.flow_key)
	LEFT JOIN project_record_flows source_flow ON
		(source_flow.tenant_id, source_flow.project_id, source_flow.type_id, source_flow.config_revision, source_flow.flow_key) =
		(r.tenant_id, r.project_id, r.type_id, automation.source_flow_config_revision, automation.source_flow_key)
	LEFT JOIN LATERAL (
		SELECT entry.item FROM jsonb_array_elements(current_flow.snapshot->'statuses') entry(item)
		WHERE entry.item->>'id' = r.status
	) status ON true
	LEFT JOIN LATERAL (
		SELECT entry.item FROM jsonb_array_elements(source_flow.snapshot#>'{nodeFlow,nodes}') entry(item)
		WHERE entry.item->>'id' = automation.source_node_id
	) source_node ON true
	LEFT JOIN LATERAL (
		SELECT string_agg(CASE WHEN COALESCE(entry.item->>'restricted', 'false') = 'true' AND recipient.role <> 'admin'
			THEN '***' ELSE entry.item->>'name' END, '、' ORDER BY entry.ordinal) AS names
		FROM jsonb_array_elements(current_flow.snapshot#>'{nodeFlow,nodes}') WITH ORDINALITY entry(item, ordinal)
		JOIN record_node_attempts attempt ON (attempt.tenant_id, attempt.project_id, attempt.record_id, attempt.current_node_id) =
			(r.tenant_id, r.project_id, r.id, entry.item->>'id')
		WHERE attempt.snapshot->>'state' = 'active' AND automation.source_node_id IS NULL
	) active_nodes ON true
	LEFT JOIN audit_events origin ON (origin.id, origin.tenant_id, origin.project_id) = (run.trigger_event_id, run.tenant_id, run.project_id)
	LEFT JOIN tenant_members op_member ON (op_member.tenant_id, op_member.id) = (origin.tenant_id, origin.actor_member_id)
	LEFT JOIN users op_user ON op_user.id = op_member.user_id
	LEFT JOIN applications op_app ON op_app.id = origin.actor_application_id
	WHERE notification.kind = 'automation_work_item' AND notification.id = ANY($3::text[]) AND ` + memberNotificationVisibility

func scanMemberNotificationContentSource(row scanner) (memberNotificationContentSource, error) {
	var source memberNotificationContentSource
	var template, node []byte
	err := row.Scan(&source.id, &template, &source.record.projectID, &source.record.recordID, &source.title, &source.number,
		&source.typeName, &source.status, &source.node, &source.nodeID, &source.nodeAttempt, &source.projectName, &source.ruleName,
		&source.actorName, &source.role, &node)
	if err == nil {
		err = json.Unmarshal(template, &source.template)
	}
	if err == nil && len(node) != 0 {
		err = json.Unmarshal(node, &source.restrictedNode)
	}
	return source, err
}

func renderMemberNotificationContents(ctx context.Context, tx *sql.Tx, actor Principal, items []MemberNotification) error {
	selected := make([]string, 0, len(items))
	for _, item := range items {
		if item.Kind == "automation_work_item" {
			selected = append(selected, item.ID)
		}
	}
	if len(selected) == 0 {
		return nil
	}
	sources, err := queryRows(ctx, tx, scanMemberNotificationContentSource, memberNotificationContentQuery,
		actor.TenantID, actor.MemberID, selected)
	if err != nil {
		return err
	}
	fieldValues, err := loadMemberNotificationFields(ctx, tx, actor, sources)
	if err != nil {
		return err
	}
	byID := indexBy(sources, func(source memberNotificationContentSource) string { return source.id })
	for i := range items {
		item := &items[i]
		source, exists := byID[item.ID]
		if !exists {
			continue
		}
		link := &NotificationLink{ProjectID: source.record.projectID, WorkItemID: source.record.recordID}
		if source.restrictedNode != nil {
			access := newRecordAccess(tx, actor, source.record.projectID)
			access.projectEditor = source.role == "editor"
			visible, err := memberNotificationNodeLinkVisible(ctx, access, source.record.recordID, *source.restrictedNode)
			if err != nil {
				return err
			}
			if visible {
				source.node = source.restrictedNode.Name
			} else {
				source.nodeID = ""
			}
		}
		if source.nodeID != "" {
			link.NodeID, link.NodeAttempt = source.nodeID, source.nodeAttempt
		}
		content, err := source.template.render(func(ref string) string {
			return source.resolve(ref, fieldValues[source.record])
		}, link)
		if err != nil {
			return err
		}
		if strings.TrimSpace(content.Title) == "" {
			content.Title = source.title
		}
		item.Content = &content
	}
	return nil
}

func (source memberNotificationContentSource) resolve(ref string, fields map[string]string) string {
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
		return source.actorName
	default:
		if value, exists := fields[strings.TrimPrefix(ref, "field.")]; exists {
			return value
		}
		return notificationMaskedValue
	}
}

type notificationFieldProjection struct {
	record   notificationRecordReference
	typeID   string
	admin    bool
	field    Field
	readable bool
	value    json.RawMessage
}

// Load live ACLs for the selected page across all projects in one query.
// A retired binding is absent here and never renders its stored value.
var memberNotificationFieldQuery = `WITH selected AS MATERIALIZED (
	SELECT DISTINCT r.tenant_id, r.project_id, r.id
	` + memberNotificationFrom + `
	WHERE notification.id = ANY($3::text[]) AND notification.kind = 'automation_work_item' AND ` + memberNotificationVisibility + `
)
SELECT r.project_id, r.id, r.type_id, recipient.role = 'admin', field.id, field.kind, field.formula,
	can_read.allowed, CASE WHEN can_read.allowed AND field.kind <> 'formula' THEN r.attributes->field.id END
FROM selected
JOIN records r ON (r.tenant_id, r.project_id, r.id) = (selected.tenant_id, selected.project_id, selected.id)
JOIN project_members recipient ON (recipient.tenant_id, recipient.project_id, recipient.member_id) = (r.tenant_id, r.project_id, $2)
JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
CROSS JOIN LATERAL (
	SELECT ` + recordFieldReadableSQL("r", "field", "$2", "recipient.role = 'admin'") + ` AS allowed
	OFFSET 0
) can_read`

func scanNotificationFieldProjection(row scanner) (notificationFieldProjection, error) {
	var entry notificationFieldProjection
	var formula, value []byte
	err := row.Scan(&entry.record.projectID, &entry.record.recordID, &entry.typeID, &entry.admin,
		&entry.field.ID, &entry.field.Kind, &formula, &entry.readable, &value)
	entry.value = value
	if err == nil && len(formula) > 0 {
		err = json.Unmarshal(formula, &entry.field.Formula)
	}
	return entry, err
}

type notificationProjectFields struct {
	admin     bool
	byType    map[string][]Field
	records   map[string]*recordFormulaProjectionRow
	requested map[string]bool
}

func loadMemberNotificationFields(ctx context.Context, tx *sql.Tx, actor Principal,
	sources []memberNotificationContentSource,
) (map[notificationRecordReference]map[string]string, error) {
	projects := make(map[string]*notificationProjectFields)
	selected := make([]string, 0, len(sources))
	for _, source := range sources {
		ids := source.template.fieldIDs()
		if len(ids) == 0 {
			continue
		}
		selected = append(selected, source.id)
		projectID := source.record.projectID
		if projects[projectID] == nil {
			projects[projectID] = &notificationProjectFields{
				byType: make(map[string][]Field), records: make(map[string]*recordFormulaProjectionRow), requested: make(map[string]bool),
			}
		}
		for _, id := range ids {
			projects[projectID].requested[id] = true
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}
	entries, err := queryRows(ctx, tx, scanNotificationFieldProjection, memberNotificationFieldQuery, actor.TenantID, actor.MemberID, selected)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		project := projects[entry.record.projectID]
		project.admin = entry.admin
		record := project.records[entry.record.recordID]
		if record == nil {
			record = &recordFormulaProjectionRow{
				id: entry.record.recordID, typeID: entry.typeID, values: make(map[string]json.RawMessage), readable: make(map[string]bool),
			}
			project.records[record.id] = record
		}
		if fields := project.byType[record.typeID]; !slices.ContainsFunc(fields, func(field Field) bool { return field.ID == entry.field.ID }) {
			project.byType[record.typeID] = append(fields, entry.field)
		}
		if entry.readable {
			record.readable[entry.field.ID] = true
			record.values[entry.field.ID] = entry.value
		}
	}
	result := make(map[notificationRecordReference]map[string]string)
	for projectID, project := range projects {
		access := newRecordAccess(tx, actor, projectID)
		access.admin = project.admin
		projectValues, err := project.render(ctx, access)
		if err != nil {
			return nil, err
		}
		for recordID, values := range projectValues {
			result[notificationRecordReference{projectID: projectID, recordID: recordID}] = values
		}
	}
	return result, nil
}

func (project notificationProjectFields) render(ctx context.Context, access recordAccess) (map[string]map[string]string, error) {
	var requested []string
	for id := range project.requested {
		requested = append(requested, id)
	}
	rows := make([]recordFormulaProjectionRow, 0, len(project.records))
	for _, record := range project.records {
		rows = append(rows, *record)
	}
	// Reuse record projection's related-record rollup checks. For ordinary
	// fields, this makes no further database calls.
	formulaFields, rollups, err := access.prepareFormulaRows(ctx, rows, project.byType, &requested)
	if err != nil {
		return nil, err
	}
	result := make(map[string]map[string]string, len(rows))
	for _, row := range rows {
		fields := make(map[string]string, len(requested))
		for id, raw := range row.values {
			if project.requested[id] {
				fields[id] = notificationFieldText(raw)
			}
		}
		for _, field := range formulaFields[row.typeID] {
			if field.Formula != nil {
				delete(fields, field.ID)
			}
		}
		for id, value := range evaluateFormulaFieldValues(formulaFields[row.typeID], row.values, row.canRead, rollups[row.id]) {
			if project.requested[id] {
				fields[id] = notificationFieldText(encodeFormulaValue(value, false))
			}
		}
		result[row.id] = fields
	}
	return result, nil
}
