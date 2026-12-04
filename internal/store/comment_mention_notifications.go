package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/authzsql"
)

const commentMentionNotificationKind = "comment_mention"

func appendCommentMentionNotificationsForEvent(ctx context.Context, tx *sql.Tx, event eventEnvelope) error {
	if event.Type != recordCommentMentionedEvent {
		return nil
	}
	data, ok := event.Data.(recordCommentMentionEventData)
	if !ok || event.Resource.Type != "work_item" || !ValidWorkItemID(event.Resource.ID) ||
		!validRecordCommentID(data.CommentID) || data.CommentRevision < 1 || len(data.MentionMemberIDs) == 0 ||
		ValidateRecordCommentMentionIDs(event.Actor.MemberID, data.MentionMemberIDs) != nil {
		return errors.New("invalid comment mention notification event")
	}
	ids := make([]string, len(data.MentionMemberIDs))
	for index := range ids {
		id, err := newSystemID()
		if err != nil {
			return err
		}
		ids[index] = id
	}
	var eligible bool
	err := tx.QueryRowContext(ctx, insertCommentMentionNotificationsQuery,
		event.TenantID, event.ProjectID, event.Resource.ID, data.CommentID, data.CommentRevision,
		data.MentionMemberIDs, ids, event.Actor.MemberID, event.EventID, event.OccurredAt).Scan(&eligible)
	if err == nil && !eligible {
		return invalidRecordCommentMentionTarget()
	}
	return err
}

// The comment command holds the project lock. Each addition to the current
// mention list is eligible once for this event, subject to the live audience.
var insertCommentMentionNotificationsQuery = `WITH pending AS MATERIALIZED (
	SELECT selected.member_id, selected.notification_id
	FROM unnest($6::text[], $7::text[]) selected(member_id, notification_id)
	WHERE NOT EXISTS (SELECT 1 FROM member_comment_mention_notifications prior
		WHERE (prior.tenant_id,prior.project_id,prior.event_id,prior.recipient_member_id)=
			($1,$2,$9,selected.member_id))
), eligible AS MATERIALIZED (
	SELECT selected.member_id,selected.notification_id
	FROM pending selected
	JOIN record_comment_mentions mention ON (mention.tenant_id,mention.project_id,mention.record_id,mention.comment_id,mention.member_id)=
		($1,$2,$3,$4,selected.member_id)
	JOIN record_comments comment ON (comment.tenant_id,comment.project_id,comment.record_id,comment.id)=
		(mention.tenant_id,mention.project_id,mention.record_id,mention.comment_id)
	JOIN records item ON (item.tenant_id,item.project_id,item.id)=(mention.tenant_id,mention.project_id,mention.record_id)
	JOIN project_members recipient ON (recipient.tenant_id,recipient.project_id,recipient.member_id)=
		(mention.tenant_id,mention.project_id,mention.member_id)
	JOIN tenant_members member ON (member.tenant_id,member.id)=(mention.tenant_id,mention.member_id)
	LEFT JOIN users account ON account.id=member.user_id
	WHERE mention.removed_at IS NULL
		AND comment.deleted_at IS NULL AND comment.revision=$5
		AND selected.member_id<>$8 AND member.disabled_at IS NULL AND (member.user_id IS NULL OR account.status='active')
		AND project_scope_is_active(mention.tenant_id,mention.project_id)
		AND ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
), inserted AS (
	INSERT INTO member_notifications (tenant_id,id,recipient_member_id,kind,created_at,latest_at)
	SELECT $1,eligible.notification_id,eligible.member_id,'comment_mention',$10,$10 FROM eligible
	WHERE (SELECT count(*) FROM eligible)=(SELECT count(*) FROM pending)
	RETURNING tenant_id,id,recipient_member_id,kind
), details AS (
	INSERT INTO member_comment_mention_notifications (tenant_id,notification_id,recipient_member_id,kind,project_id,record_id,comment_id,event_id)
	SELECT tenant_id,id,recipient_member_id,kind,$2,$3,$4,$9 FROM inserted
)
SELECT (SELECT count(*) FROM eligible)=(SELECT count(*) FROM pending)`

func commentMentionNotificationContent(projectID, recordID, commentID, title string, archived bool) *NotificationContent {
	link := &NotificationLink{ProjectID: projectID, WorkItemID: recordID, Archived: archived}
	if !archived {
		link.CommentID = commentID
	}
	return &NotificationContent{Title: "你在「" + title + "」的评论中被提及", Link: link}
}
