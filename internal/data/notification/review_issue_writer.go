package notification

import (
	"context"
	"database/sql"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

const reviewIssueNotificationKind = "review_issue"

type reviewIssueNotificationRecipient struct {
	memberID       string
	role           string
	direct         bool
	restrictedNode []byte
}

// AppendReviewIssueNotificationsTx appends issue notices to the live eligible audience.
func AppendReviewIssueNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationtx.ReviewIssueWrite) error {
	event := input.Event
	statement := `WITH candidate_members AS (
	SELECT member_id,true AS direct FROM record_assignees WHERE (tenant_id,project_id,record_id)=($1,$2,$4::uuid)
	UNION ALL
	SELECT member_id,record_id=$4::uuid FROM record_followers WHERE (tenant_id,project_id)=($1,$2) AND record_id IN ($3::uuid,$4::uuid)
), candidates AS (
	SELECT member_id,bool_or(direct) AS direct FROM candidate_members GROUP BY member_id
)
SELECT candidate.member_id,recipient.role,candidate.direct,
	CASE WHEN node.item->>'restricted'='true' THEN node.item END
FROM record_review_issues binding
JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(binding.tenant_id,binding.project_id,binding.issue_record_id)
JOIN records source ON (source.tenant_id,source.project_id,source.id)=(binding.tenant_id,binding.project_id,binding.source_record_id)
JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.type_id,flow.config_revision,flow.flow_key)
	=(source.tenant_id,source.project_id,source.type_id,binding.source_flow_config_revision,binding.source_workflow_id)
JOIN LATERAL (SELECT item FROM jsonb_array_elements(flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
	WHERE item->>'id'=binding.source_node_id) node ON true
CROSS JOIN candidates candidate
JOIN project_members recipient ON (recipient.tenant_id,recipient.project_id,recipient.member_id)=($1,$2,candidate.member_id)
JOIN tenant_members member ON (member.tenant_id,member.id)=(recipient.tenant_id,recipient.member_id)
LEFT JOIN users account ON account.id=member.user_id
WHERE (binding.tenant_id,binding.project_id,binding.source_record_id,binding.issue_record_id,binding.source_workflow_id,binding.source_node_id)
	=($1,$2,$3::uuid,$4::uuid,$5,$6) AND candidate.member_id<>$7 AND member.disabled_at IS NULL
	AND (member.user_id IS NULL OR account.status='active') AND project_scope_is_active(binding.tenant_id,binding.project_id)
	AND ` + authzsql.RowVisible(authzsql.Table("issue"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `
	AND (candidate.direct OR ` + authzsql.RowVisible(authzsql.Table("source"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `)
ORDER BY candidate.member_id COLLATE "C"`
	rows, err := tx.QueryContext(ctx, statement, event.TenantID, event.ProjectID, input.RecordID, input.IssueRecordID, input.WorkflowID, input.NodeID, event.ActorMemberID)
	if err != nil {
		return err
	}
	recipients, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (reviewIssueNotificationRecipient, error) {
		var recipient reviewIssueNotificationRecipient
		err := row.Scan(&recipient.memberID, &recipient.role, &recipient.direct, &recipient.restrictedNode)
		return recipient, err
	})
	if err != nil {
		return err
	}
	members, notifications := make([]string, 0, len(recipients)), make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		// Direct recipients need the issue itself. Source followers also need permission to read the review node.
		if !recipient.direct && len(recipient.restrictedNode) > 0 && recipient.role != "admin" {
			visible, err := input.CanReadRestrictedNode(ctx, tx, recipient.memberID, recipient.role, recipient.restrictedNode)
			if err != nil {
				return err
			}
			if !visible {
				continue
			}
		}
		id, err := platformid.NewString()
		if err != nil {
			return err
		}
		members, notifications = append(members, recipient.memberID), append(notifications, id)
	}
	if len(members) == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, insertReviewIssueNotificationsSQL, event.TenantID, event.ProjectID, input.IssueRecordID, event.ID, event.OccurredAt, members, notifications)
	return err
}

const insertReviewIssueNotificationsSQL = `WITH headers AS (
	INSERT INTO member_notifications (tenant_id,id,recipient_member_id,kind,created_at,latest_at)
	SELECT $1,selected.notification_id,selected.member_id,'review_issue',$5,$5
	FROM unnest($6::text[],$7::text[]) selected(member_id,notification_id)
	LEFT JOIN member_notification_preferences pref
		ON (pref.tenant_id,pref.member_id)=($1,selected.member_id)
	WHERE NOT ('review_issue'=ANY(COALESCE(pref.muted_kinds,'{}'::text[])))
		AND NOT ($2=ANY(COALESCE(pref.muted_project_ids,'{}'::text[])))
		AND NOT EXISTS (SELECT 1 FROM member_review_issue_notifications prior
		WHERE (prior.tenant_id,prior.project_id,prior.event_id,prior.recipient_member_id)=($1,$2,$4,selected.member_id))
	RETURNING tenant_id,id,recipient_member_id,kind
)
INSERT INTO member_review_issue_notifications (tenant_id,notification_id,recipient_member_id,kind,project_id,issue_record_id,event_id)
SELECT tenant_id,id,recipient_member_id,kind,$2,$3,$4 FROM headers`
