package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type notificationRecordReference struct {
	projectID string
	recordID  string
}

type memberNotificationContentSource struct {
	id             string
	template       notificationmodel.NotificationTemplate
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
	restrictedNode *notificationNode
}

const memberNotificationContentQuery = `SELECT notification.id, automation.notification_template,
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
	WHERE notification.kind = 'automation_work_item' AND notification.id = ANY($3::text[]) AND `

func scanMemberNotificationContentSource(row platformdb.RowScanner) (memberNotificationContentSource, error) {
	var source memberNotificationContentSource
	var template, node []byte
	err := row.Scan(&source.id, &template, &source.record.projectID, &source.record.recordID, &source.title, &source.number,
		&source.typeName, &source.status, &source.node, &source.nodeID, &source.nodeAttempt, &source.projectName, &source.ruleName,
		&source.actorName, &source.role, &node)
	if err == nil {
		err = json.Unmarshal(template, &source.template)
	}
	if err == nil && len(node) != 0 {
		source.restrictedNode, err = decodeNotificationNode(node)
	}
	return source, err
}

func (s *Service) renderMemberNotificationContents(ctx context.Context, tx *sql.Tx, actor authz.Subject, items []notificationbiz.MemberNotification) error {
	selected := make([]string, 0, len(items))
	for _, item := range items {
		if item.Kind == "automation_work_item" {
			selected = append(selected, item.ID)
		}
	}
	if len(selected) == 0 {
		return nil
	}
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	rows, err := tx.QueryContext(ctx, memberNotificationContentQuery+visibility,
		actor.TenantID(), actor.MemberID(), selected)
	if err != nil {
		return err
	}
	sources, err := platformdb.ScanRows(rows, scanMemberNotificationContentSource)
	if err != nil {
		return err
	}
	fieldValues, err := s.loadMemberNotificationFields(ctx, tx, actor, sources)
	if err != nil {
		return err
	}
	byID := make(map[string]memberNotificationContentSource, len(sources))
	for _, source := range sources {
		byID[source.id] = source
	}
	for i := range items {
		item := &items[i]
		source, exists := byID[item.ID]
		if !exists {
			continue
		}
		link := &NotificationLink{ProjectID: source.record.projectID, WorkItemID: source.record.recordID}
		if source.restrictedNode != nil {
			visible, err := s.collaborators.Inbox.NodeLinkVisible(ctx, tx, actor, source.record.projectID, source.record.recordID, source.role, source.restrictedNode.raw)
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
		content, err := source.template.Render(func(ref string) string {
			return source.resolve(ref, fieldValues[source.record.projectID][source.record.recordID])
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

// Load live ACLs for the selected page across all projects in one query.
// A retired binding is absent here and never renders its stored value.
const memberNotificationFieldQueryStart = `WITH selected AS MATERIALIZED (
	SELECT DISTINCT r.tenant_id, r.project_id, r.id
	` + memberNotificationFrom + `
	WHERE notification.id = ANY($3::text[]) AND notification.kind = 'automation_work_item' AND `

const memberNotificationFieldQueryFields = `
)
SELECT r.project_id, r.id, r.type_id, recipient.role = 'admin', field.id, field.kind, field.formula,
	can_read.allowed, CASE WHEN can_read.allowed AND field.kind <> 'formula' THEN r.attributes->field.id END
FROM selected
JOIN records r ON (r.tenant_id, r.project_id, r.id) = (selected.tenant_id, selected.project_id, selected.id)
JOIN project_members recipient ON (recipient.tenant_id, recipient.project_id, recipient.member_id) = (r.tenant_id, r.project_id, $2)
JOIN field_defs field ON (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
CROSS JOIN LATERAL (
	SELECT CASE WHEN `

const memberNotificationFieldQueryAllowed = ` THEN true ELSE false END AS allowed
	OFFSET 0
) can_read`

func scanNotificationFieldProjection(row platformdb.RowScanner) (notificationmodel.FieldProjection, error) {
	var entry notificationmodel.FieldProjection
	var formula, value []byte
	err := row.Scan(&entry.ProjectID, &entry.RecordID, &entry.TypeID, &entry.Admin, &entry.FieldID, &entry.Kind, &formula, &entry.Readable, &value)
	entry.Formula, entry.Value = formula, value
	return entry, err
}

func (s *Service) loadMemberNotificationFields(ctx context.Context, tx *sql.Tx, actor authz.Subject,
	sources []memberNotificationContentSource,
) (map[string]map[string]map[string]string, error) {
	requested := make(map[string]map[string]bool)
	selected := make([]string, 0, len(sources))
	for _, source := range sources {
		ids := source.template.FieldIDs()
		if len(ids) == 0 {
			continue
		}
		selected = append(selected, source.id)
		projectID := source.record.projectID
		if requested[projectID] == nil {
			requested[projectID] = make(map[string]bool)
		}
		for _, id := range ids {
			requested[projectID][id] = true
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	statement := memberNotificationFieldQueryStart + visibility + memberNotificationFieldQueryFields +
		authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("recipient.role = 'admin'")) +
		memberNotificationFieldQueryAllowed
	rows, err := tx.QueryContext(ctx, statement, actor.TenantID(), actor.MemberID(), selected)
	if err != nil {
		return nil, err
	}
	entries, err := platformdb.ScanRows(rows, scanNotificationFieldProjection)
	if err != nil {
		return nil, err
	}
	return s.collaborators.Inbox.ProjectFields(ctx, tx, actor, entries, requested)
}

type notificationNode struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Restricted bool   `json:"restricted"`
	raw        json.RawMessage
}

func decodeNotificationNode(raw []byte) (*notificationNode, error) {
	var node *notificationNode
	err := json.Unmarshal(raw, &node)
	if node != nil {
		node.raw = raw
	}
	return node, err
}
