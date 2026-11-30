package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	node      *ProjectWorkflowNode
	attempt   int
}

var followerNotificationContentQuery = `SELECT notification.id, r.project_id, r.id, r.title, recipient.role, followed.event_type,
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
	WHERE notification.kind='followed_work_item' AND notification.id=ANY($3::text[]) AND ` + memberNotificationVisibility

func scanFollowerNotificationContentSource(row scanner) (followerNotificationContentSource, error) {
	var source followerNotificationContentSource
	var node []byte
	err := row.Scan(&source.id, &source.record.projectID, &source.record.recordID, &source.title, &source.role, &source.eventType,
		&source.archived, &source.deleted, &source.commentID, &node, &source.attempt)
	if err == nil && len(node) != 0 {
		err = json.Unmarshal(node, &source.node)
	}
	return source, err
}

func renderFollowerNotifications(ctx context.Context, tx *sql.Tx, actor Principal, items []MemberNotification) error {
	selected := make([]string, 0, len(items))
	for _, item := range items {
		if item.Kind == followerNotificationKind {
			selected = append(selected, item.ID)
		}
	}
	if len(selected) == 0 {
		return nil
	}
	sources, err := queryRows(ctx, tx, scanFollowerNotificationContentSource, followerNotificationContentQuery,
		actor.TenantID, actor.MemberID, selected)
	if err != nil {
		return err
	}
	byID := indexBy(sources, func(source followerNotificationContentSource) string { return source.id })
	for i := range items {
		item := &items[i]
		source, exists := byID[item.ID]
		if !exists {
			continue
		}
		content, err := source.content(ctx, tx, actor)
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

func (source followerNotificationContentSource) content(ctx context.Context, tx *sql.Tx, actor Principal) (NotificationContent, error) {
	access := newRecordAccess(tx, actor, source.record.projectID)
	access.admin = source.role == "admin"
	access.projectEditor = source.role == "editor"
	if source.deleted {
		visible, err := followerRecycleLinkVisible(ctx, access, source.record.recordID)
		if err != nil || !visible {
			return NotificationContent{Title: "你关注的一项工作项已移入回收站"}, err
		}
	}
	link := &NotificationLink{ProjectID: source.record.projectID, WorkItemID: source.record.recordID,
		Archived: source.archived && !source.deleted, RecycleBin: source.deleted}
	if !link.Archived && !link.RecycleBin {
		link.CommentID = source.commentID
	}
	if source.node != nil {
		visible, err := memberNotificationNodeLinkVisible(ctx, access, source.record.recordID, *source.node)
		if err != nil {
			return NotificationContent{}, err
		}
		if visible {
			link.NodeID, link.NodeAttempt = source.node.ID, source.attempt
		}
	}
	return NotificationContent{Title: followerNotificationTitle(source.eventType, source.title), Link: link}, nil
}

func followerRecycleLinkVisible(ctx context.Context, access recordAccess, recordID string) (bool, error) {
	if access.admin || !access.projectEditor {
		return access.admin, nil
	}
	record, err := access.loadRecordRecycleTarget(ctx, recordID, true)
	if err == nil {
		err = access.requireRecordRecycleAction(ctx, record, recordRecoverAction, false)
	}
	var denied *Error
	if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
		return false, nil
	}
	return err == nil, err
}

func memberNotificationNodeLinkVisible(ctx context.Context, access recordAccess, recordID string, node ProjectWorkflowNode) (bool, error) {
	if !node.Restricted || access.admin {
		return true, nil
	}
	if !access.projectEditor {
		return false, nil
	}
	record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return false, err
	}
	manages, err := canManageRestrictedRecordNode(ctx, access, record)
	if err != nil || manages {
		return manages, err
	}
	var explicit []string
	if effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
		if err != nil {
			return false, err
		}
		explicit = sets[node.ID]
	}
	assignees, _, err := resolveRecordNodeAssignees(ctx, access.tx, access.actor.TenantID, access.projectID,
		recordID, record.RoleAssignments, node, explicit)
	return assignees[access.actor.MemberID], err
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
	case recordAssigneesChangedEvent:
		change = "的负责人已变更"
	case recordRolesChangedEvent, recordNodeAssigneesChangedEvent:
		change = "的节点负责人已变更"
	case recordCommentCreatedEvent:
		change = "收到新评论"
	case "work_item.archived":
		change = "已归档"
	case "work_item.restored":
		change = "已从归档恢复"
	case recordDeletedEvent:
		change = "已移入回收站"
	case recordRecoveredEvent:
		change = "已从回收站恢复"
	}
	return "「" + title + "」" + change
}
