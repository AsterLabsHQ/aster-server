package notification

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const commentMentionNotificationKind = "comment_mention"

// AppendCommentMentionNotificationsTx appends the event for all eligible mention targets or rejects it.
// Mentions are mandatory and bypass member notification preferences and muted projects.
func AppendCommentMentionNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationmodel.CommentMentionWrite) error {
	event := input.Event
	ids := make([]string, len(input.MemberIDs))
	for index := range ids {
		id, err := platformid.NewString()
		if err != nil {
			return err
		}
		ids[index] = id
	}
	statement := `WITH pending AS MATERIALIZED (
	SELECT selected.member_id, selected.notification_id
	FROM unnest($6::text[], $7::text[]) selected(member_id, notification_id)
	WHERE NOT EXISTS (SELECT 1 FROM member_comment_mention_notifications prior
		WHERE (prior.tenant_id,prior.project_id,prior.event_id,prior.recipient_member_id)=
			($1,$2,$9,selected.member_id))
), eligible AS MATERIALIZED (
	SELECT selected.member_id,selected.notification_id,comment.parent_comment_id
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
		AND (eligible.parent_comment_id IS NULL OR (
			NOT EXISTS (SELECT 1 FROM member_follower_notifications delivered
				WHERE (delivered.tenant_id,delivered.project_id,delivered.record_id,delivered.comment_id,delivered.recipient_member_id)=
					($1,$2,$3,$4,eligible.member_id))
			AND NOT EXISTS (SELECT 1 FROM member_comment_mention_notifications delivered
				WHERE (delivered.tenant_id,delivered.project_id,delivered.record_id,delivered.comment_id,delivered.recipient_member_id)=
					($1,$2,$3,$4,eligible.member_id))))
	RETURNING tenant_id,id,recipient_member_id,kind
), details AS (
	INSERT INTO member_comment_mention_notifications (tenant_id,notification_id,recipient_member_id,kind,project_id,record_id,comment_id,event_id)
	SELECT tenant_id,id,recipient_member_id,kind,$2,$3,$4,$9 FROM inserted
)
SELECT (SELECT count(*) FROM eligible)=(SELECT count(*) FROM pending)`
	var eligible bool
	err := tx.QueryRowContext(ctx, statement, event.TenantID, event.ProjectID, input.RecordID, input.CommentID, input.CommentRevision, input.MemberIDs, ids, event.ActorMemberID, event.ID, event.OccurredAt).Scan(&eligible)
	if err == nil && !eligible {
		return errs.Invalid("invalid_record_comment_mentions", "被提及的人须为能够读取此工作项的有效项目成员")
	}
	return err
}
