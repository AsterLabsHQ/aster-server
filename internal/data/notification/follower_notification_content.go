package notification

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type followerNotificationContentSource struct {
	id        string
	record    notificationRecordReference
	workItem  notificationbiz.NotificationWorkItem
	status    notificationbiz.NotificationStatusChange
	role      string
	eventType string
	archived  bool
	deleted   bool
	commentID string
	node      *notificationNode
	attempt   int
}

const followerNotificationContentQuery = `SELECT notification.id, r.project_id, r.id, r.title, recipient.role, followed.event_type,
	r.archived_at IS NOT NULL, r.deleted_at IS NOT NULL, COALESCE(comment.id::text,''),
	source_node.item, COALESCE(followed.source_node_attempt,0), ` + recordDisplayCodeSQL + `,
	COALESCE(change.details->>'previousStatus',''), COALESCE(previous_status.name,''),
	COALESCE(change.details->>'status',''), COALESCE(new_status.name,'')
	` + memberNotificationFrom + `
	LEFT JOIN record_comments comment ON (comment.tenant_id,comment.project_id,comment.record_id,comment.id)=
		(followed.tenant_id,followed.project_id,followed.record_id,followed.comment_id) AND comment.deleted_at IS NULL
	LEFT JOIN project_record_flows flow ON
		(flow.tenant_id,flow.project_id,flow.type_id,flow.config_revision,flow.flow_key)=
		(r.tenant_id,r.project_id,r.type_id,r.flow_config_revision,r.flow_key)
		AND (flow.config_revision,flow.flow_key)=(followed.source_flow_config_revision,followed.source_flow_key)
		AND r.archived_at IS NULL AND r.deleted_at IS NULL
	LEFT JOIN LATERAL (
		SELECT entry.item FROM jsonb_array_elements(flow.snapshot#>'{nodeFlow,nodes}') entry(item)
		WHERE entry.item->>'id'=followed.source_node_id
	) source_node ON true
	LEFT JOIN audit_events change ON (change.tenant_id,change.project_id,change.id)=
		(followed.tenant_id,followed.project_id,followed.event_id) AND followed.event_type='work_item.status_changed'
	LEFT JOIN project_record_flows current_flow ON change.id IS NOT NULL AND
		(current_flow.tenant_id,current_flow.project_id,current_flow.type_id,current_flow.config_revision,current_flow.flow_key)=
		(r.tenant_id,r.project_id,r.type_id,r.flow_config_revision,r.flow_key)
	LEFT JOIN LATERAL (
		SELECT entry.item->>'name' AS name FROM jsonb_array_elements(current_flow.snapshot->'statuses') entry(item)
		WHERE entry.item->>'id'=change.details->>'previousStatus'
	) previous_status ON true
	LEFT JOIN LATERAL (
		SELECT entry.item->>'name' AS name FROM jsonb_array_elements(current_flow.snapshot->'statuses') entry(item)
		WHERE entry.item->>'id'=change.details->>'status'
	) new_status ON true
	WHERE notification.kind='followed_work_item' AND notification.id=ANY($3::text[]) AND `

func scanFollowerNotificationContentSource(row platformdb.RowScanner) (followerNotificationContentSource, error) {
	var source followerNotificationContentSource
	var node []byte
	err := row.Scan(&source.id, &source.record.projectID, &source.record.recordID, &source.workItem.Title, &source.role, &source.eventType,
		&source.archived, &source.deleted, &source.commentID, &node, &source.attempt, &source.workItem.DisplayCode,
		&source.status.PreviousStatus, &source.status.PreviousStatusName, &source.status.Status, &source.status.StatusName)
	if err == nil && len(node) != 0 {
		source.node, err = decodeNotificationNode(node)
	}
	return source, err
}

func (s *Service) renderFollowerNotifications(ctx context.Context, tx *sql.Tx, actor authz.Subject, items []notificationbiz.MemberNotification) error {
	selected := make([]string, 0, len(items))
	for _, item := range items {
		if item.Kind == followerNotificationKind {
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
	rows, err := tx.QueryContext(ctx, followerNotificationContentQuery+visibility,
		actor.TenantID(), actor.MemberID(), selected)
	if err != nil {
		return err
	}
	sources, err := platformdb.ScanRows(rows, scanFollowerNotificationContentSource)
	if err != nil {
		return err
	}
	byID := make(map[string]followerNotificationContentSource, len(sources))
	for _, source := range sources {
		byID[source.id] = source
	}
	for i := range items {
		item := &items[i]
		source, exists := byID[item.ID]
		if !exists {
			continue
		}
		content, err := s.followerNotificationContent(ctx, tx, actor, source)
		if err != nil {
			return err
		}
		item.Content = &content
		if content.Link == nil {
			item.RecordID = ""
		}
	}
	return nil
}

func (s *Service) followerNotificationContent(ctx context.Context, tx *sql.Tx, actor authz.Subject, source followerNotificationContentSource) (notificationbiz.NotificationContent, error) {
	if source.deleted {
		visible, err := s.collaborators.Inbox.RecycleLinkVisible(ctx, tx, actor, source.record.projectID, source.record.recordID, source.role)
		if err != nil || !visible {
			return notificationbiz.NotificationContent{Title: "你关注的一项工作项已移入回收站"}, err
		}
	}
	link := &NotificationLink{ProjectID: source.record.projectID, WorkItemID: source.record.recordID,
		Archived: source.archived && !source.deleted, RecycleBin: source.deleted}
	if !link.Archived && !link.RecycleBin {
		link.CommentID = source.commentID
	}
	if source.node != nil {
		visible, err := s.collaborators.Inbox.NodeLinkVisible(ctx, tx, actor, source.record.projectID, source.record.recordID, source.role, source.node.raw)
		if err != nil {
			return notificationbiz.NotificationContent{}, err
		}
		if visible {
			link.NodeID, link.NodeAttempt = source.node.ID, source.attempt
		}
	}
	content := notificationbiz.NotificationContent{Title: followerNotificationTitle(source.eventType, source.workItem.Title), Link: link, WorkItem: &source.workItem}
	if source.status.Status != "" {
		content.StatusChange = &source.status
	}
	return content, nil
}

func followerNotificationTitle(eventType, title string) string {
	var change string
	switch eventType {
	case "work_item.status_changed":
		change = "的状态已变更"
	case "work_item.workflow_migrated":
		change = "的流程进度已更新"
	case eventmodel.RecordTypeChangedEvent:
		change = "的类型已变更"
	case "work_item.node_completed":
		change = "有节点已完成"
	case "work_item.node_returned":
		change = "有节点已退回"
	case eventmodel.RecordAssigneesChangedEvent:
		change = "的负责人已变更"
	case eventmodel.RecordRolesChangedEvent, eventmodel.RecordNodeAssigneesChangedEvent:
		change = "的节点负责人已变更"
	case "work_item.comment_created":
		change = "收到新评论"
	case "work_item.archived":
		change = "已归档"
	case "work_item.restored":
		change = "已从归档恢复"
	case eventmodel.RecordTerminatedEvent:
		change = "已终止"
	case eventmodel.RecordResumedEvent:
		change = "已从终止恢复"
	case eventmodel.RecordFrozenEvent:
		change = "已冻结"
	case eventmodel.RecordUnfrozenEvent:
		change = "已解冻"
	case eventmodel.RecordDeletedEvent:
		change = "已移入回收站"
	case eventmodel.RecordRecoveredEvent:
		change = "已从回收站恢复"
	}
	return "「" + title + "」" + change
}
