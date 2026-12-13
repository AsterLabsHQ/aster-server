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
	title     string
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
	source_node.item, COALESCE(followed.source_node_attempt,0)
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
	WHERE notification.kind='followed_work_item' AND notification.id=ANY($3::text[]) AND `

func scanFollowerNotificationContentSource(row platformdb.RowScanner) (followerNotificationContentSource, error) {
	var source followerNotificationContentSource
	var node []byte
	err := row.Scan(&source.id, &source.record.projectID, &source.record.recordID, &source.title, &source.role, &source.eventType,
		&source.archived, &source.deleted, &source.commentID, &node, &source.attempt)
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
	return notificationbiz.NotificationContent{Title: followerNotificationTitle(source.eventType, source.title), Link: link}, nil
}

func followerNotificationTitle(eventType, title string) string {
	var change string
	switch eventType {
	case "work_item.status_changed":
		change = "的状态已变更"
	case "work_item.workflow_migrated":
		change = "的流程进度已更新"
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
	case eventmodel.RecordDeletedEvent:
		change = "已移入回收站"
	case eventmodel.RecordRecoveredEvent:
		change = "已从回收站恢复"
	}
	return "「" + title + "」" + change
}
