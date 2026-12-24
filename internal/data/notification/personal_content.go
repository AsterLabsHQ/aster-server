package notification

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type personalNotificationContentSource struct {
	id       string
	kind     string
	record   notificationRecordReference
	workItem notificationbiz.NotificationWorkItem
	role     string
	archived bool
	hasNode  bool
	node     *notificationNode
	attempt  int
	duePhase string
	dueDate  string
}

const personalNotificationContentQuery = `SELECT notification.id, notification.kind, r.project_id, r.id, r.title,
	` + recordDisplayCodeSQL + `, recipient.role, r.archived_at IS NOT NULL,
	personal.source_node_id IS NOT NULL, source_node.item, COALESCE(personal.source_node_attempt, 0),
	COALESCE(personal.due_phase, ''), COALESCE(to_char(personal.due_date, 'YYYY-MM-DD'), '')
	` + memberNotificationFrom + `
	LEFT JOIN project_record_flows flow ON
		(flow.tenant_id, flow.project_id, flow.type_id, flow.config_revision, flow.flow_key) =
		(r.tenant_id, r.project_id, r.type_id, r.flow_config_revision, r.flow_key)
		AND (flow.config_revision, flow.flow_key) = (personal.source_flow_config_revision, personal.source_flow_key)
		AND r.archived_at IS NULL AND r.deleted_at IS NULL
	LEFT JOIN LATERAL (
		SELECT entry.item FROM jsonb_array_elements(flow.snapshot #> '{nodeFlow,nodes}') entry(item)
		WHERE entry.item->>'id' = personal.source_node_id
	) source_node ON true
	WHERE notification.kind IN ('` + notificationmodel.WorkItemAssignedKind + `','` + notificationmodel.WorkItemNodeAssignedKind + `','` + notificationmodel.WorkItemDueKind + `')
		AND notification.id = ANY($3::text[]) AND `

func scanPersonalNotificationContentSource(row platformdb.RowScanner) (personalNotificationContentSource, error) {
	var source personalNotificationContentSource
	var node []byte
	err := row.Scan(&source.id, &source.kind, &source.record.projectID, &source.record.recordID, &source.workItem.Title,
		&source.workItem.DisplayCode, &source.role, &source.archived, &source.hasNode, &node, &source.attempt,
		&source.duePhase, &source.dueDate)
	if err == nil && len(node) != 0 {
		source.node, err = decodeNotificationNode(node)
	}
	return source, err
}

func (s *Service) renderPersonalNotifications(ctx context.Context, tx *sql.Tx, actor authz.Subject, items []notificationbiz.MemberNotification) error {
	selected := make([]string, 0, len(items))
	for _, item := range items {
		switch item.Kind {
		case notificationmodel.WorkItemAssignedKind, notificationmodel.WorkItemNodeAssignedKind, notificationmodel.WorkItemDueKind:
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
	rows, err := tx.QueryContext(ctx, personalNotificationContentQuery+visibility,
		actor.TenantID(), actor.MemberID(), selected)
	if err != nil {
		return err
	}
	sources, err := platformdb.ScanRows(rows, scanPersonalNotificationContentSource)
	if err != nil {
		return err
	}
	byID := make(map[string]personalNotificationContentSource, len(sources))
	for _, source := range sources {
		byID[source.id] = source
	}
	for i := range items {
		item := &items[i]
		source, exists := byID[item.ID]
		if !exists {
			continue
		}
		content, err := s.personalNotificationContent(ctx, tx, actor, source)
		if err != nil {
			return err
		}
		item.Content = &content
	}
	return nil
}

func (s *Service) personalNotificationContent(ctx context.Context, tx *sql.Tx, actor authz.Subject, source personalNotificationContentSource) (notificationbiz.NotificationContent, error) {
	link := &NotificationLink{ProjectID: source.record.projectID, WorkItemID: source.record.recordID, Archived: source.archived}
	var visibleNode *notificationNode
	if source.node != nil {
		visible := !source.node.Restricted || source.role == "admin"
		if s.collaborators.Inbox.NodeLinkVisible != nil {
			var err error
			visible, err = s.collaborators.Inbox.NodeLinkVisible(ctx, tx, actor, source.record.projectID, source.record.recordID, source.role, source.node.raw)
			if err != nil {
				return notificationbiz.NotificationContent{}, err
			}
		}
		if visible {
			visibleNode = source.node
			link.NodeID, link.NodeAttempt = source.node.ID, source.attempt
		}
	}
	workItem := source.workItem
	content := notificationbiz.NotificationContent{Link: link, WorkItem: &workItem}
	if visibleNode != nil {
		content.Node = &notificationbiz.NotificationNode{
			NodeID:      visibleNode.ID,
			NodeName:    visibleNode.Name,
			NodeAttempt: source.attempt,
		}
	}
	switch source.kind {
	case notificationmodel.WorkItemAssignedKind:
		content.Title = "你被指派负责「" + workItem.Title + "」"
	case notificationmodel.WorkItemNodeAssignedKind:
		if visibleNode != nil && visibleNode.Name != "" {
			content.Title = "「" + workItem.Title + "」的节点「" + visibleNode.Name + "」需要你处理"
		} else {
			content.Title = "「" + workItem.Title + "」有节点需要你处理"
		}
	case notificationmodel.WorkItemDueKind:
		content.Due = &notificationbiz.NotificationDue{Phase: source.duePhase, DueDate: source.dueDate}
		suffix := "将于明日到期"
		if source.duePhase == notificationmodel.DuePhaseOverdue {
			suffix = "已逾期"
		}
		if source.hasNode {
			if visibleNode != nil && visibleNode.Name != "" {
				content.Title = "「" + workItem.Title + "」的节点「" + visibleNode.Name + "」" + suffix
			} else {
				content.Title = "「" + workItem.Title + "」有节点" + suffix
			}
		} else {
			content.Title = "「" + workItem.Title + "」" + suffix
		}
	}
	return content, nil
}
