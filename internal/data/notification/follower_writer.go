package notification

import (
	"context"
	"database/sql"

	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

const followerNotificationKind = "followed_work_item"

// AppendFollowerNotificationsTx selects the live audience before appending follower receipts.
func AppendFollowerNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationtx.FollowerWrite) error {
	recipients, err := loadFollowerNotificationRecipients(ctx, tx, input, nil)
	if err != nil || len(recipients) == 0 {
		return err
	}
	if input.RoleChangeCheck != nil {
		changed, err := input.RoleChangeCheck(ctx, tx)
		if err != nil || !changed {
			return err
		}
	}
	event := input.Event
	if err := LockMemberNotificationRecipientsTx(ctx, tx, event.TenantID, []string{event.ProjectID}, recipients); err != nil {
		return err
	}
	// Independent authorization changes may commit while this writer waits on
	// recipient locks. Test only the locked recipients in the new snapshot.
	recipients, err = loadFollowerNotificationRecipients(ctx, tx, input, recipients)
	if err != nil || len(recipients) == 0 {
		return err
	}
	return writeFollowerNotifications(ctx, tx, input, recipients)
}

func loadFollowerNotificationRecipients(ctx context.Context, tx *sql.Tx, input notificationtx.FollowerWrite, candidates []string) ([]string, error) {
	event := input.Event
	statement := `SELECT followed.member_id FROM record_followers followed
	JOIN records item ON (item.tenant_id,item.project_id,item.id)=(followed.tenant_id,followed.project_id,followed.record_id)
	JOIN project_members recipient ON (recipient.tenant_id,recipient.project_id,recipient.member_id)=
		(followed.tenant_id,followed.project_id,followed.member_id)
	JOIN tenant_members member ON (member.tenant_id,member.id)=(followed.tenant_id,followed.member_id)
	LEFT JOIN users account ON account.id=member.user_id
	LEFT JOIN member_notification_preferences pref
		ON (pref.tenant_id,pref.member_id)=(followed.tenant_id,followed.member_id)
	WHERE (followed.tenant_id,followed.project_id,followed.record_id)=($1,$2,$3)
		AND ($7::text[] IS NULL OR followed.member_id=ANY($7))
		AND followed.member_id<>$4 AND member.disabled_at IS NULL
		AND (member.user_id IS NULL OR account.status='active')
		AND project_scope_is_active(followed.tenant_id,followed.project_id)
		AND NOT ('followed_work_item'=ANY(COALESCE(pref.muted_kinds,'{}'::text[])))
		AND NOT (followed.project_id=ANY(COALESCE(pref.muted_project_ids,'{}'::text[])))
		AND NOT EXISTS (
			SELECT 1 FROM record_comment_mentions mention
			WHERE (mention.tenant_id,mention.project_id,mention.record_id,mention.comment_id,mention.member_id)=
				(followed.tenant_id,followed.project_id,followed.record_id,NULLIF($6::text,'')::uuid,followed.member_id)
				AND mention.removed_at IS NULL)
		AND NOT EXISTS (
			SELECT 1 FROM member_personal_notifications personal
			WHERE (personal.tenant_id,personal.project_id,personal.event_id,personal.recipient_member_id)=
				(followed.tenant_id,followed.project_id,$8,followed.member_id))
		AND CASE WHEN $5::boolean THEN (TRUE AND ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) +
		`) ELSE (TRUE AND ` + authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) + `) END
	ORDER BY followed.member_id COLLATE "C"`
	rows, err := tx.QueryContext(ctx, statement, event.TenantID, event.ProjectID, input.RecordID, event.ActorMemberID, event.Type == eventmodel.RecordDeletedEvent, input.CommentID, candidates, event.ID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

// WriteFollowerNotificationsTx appends receipts for recipients selected under the caller transaction.
func WriteFollowerNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationtx.FollowerWrite, recipients []string) error {
	if err := LockMemberNotificationRecipientsTx(ctx, tx, input.Event.TenantID, []string{input.Event.ProjectID}, recipients); err != nil {
		return err
	}
	return writeFollowerNotifications(ctx, tx, input, recipients)
}

func writeFollowerNotifications(ctx context.Context, tx *sql.Tx, input notificationtx.FollowerWrite, recipients []string) error {
	event := input.Event
	ids, actionSeeds, err := newMemberNotificationAddresses(len(recipients), input.NodeID != "")
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, insertFollowerNotificationsQuery, event.TenantID, event.ProjectID,
		input.RecordID, event.ID, event.Type, event.OccurredAt, recipients, ids, input.CommentID, input.NodeID, input.Attempt, actionSeeds)
	return err
}

// Keep one typed detail for each recipient of an event. The notification
// locks stay held until the event and all details commit.
const insertFollowerNotificationsQuery = `WITH source AS (
	SELECT item.tenant_id,item.project_id,item.id AS record_id,
		node.node_id AS source_node_id,node.attempt AS source_node_attempt,
		CASE WHEN node.node_id IS NOT NULL THEN item.flow_key END AS source_flow_key,
		CASE WHEN node.node_id IS NOT NULL THEN item.flow_config_revision END AS source_flow_config_revision
	FROM records item LEFT JOIN LATERAL (
		SELECT attempt.node_id,attempt.attempt FROM record_node_attempts attempt
		WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.node_id)=($1,$2,$3,$10)
			AND (($11::integer>0 AND attempt.attempt=$11) OR ($11=0 AND attempt.current_node_id=$10))
	) node ON true
	WHERE (item.tenant_id,item.project_id,item.id)=($1,$2,$3)
), candidates AS MATERIALIZED (
	SELECT source.*,selected.member_id,selected.notification_id,'followed_work_item' AS kind,NULL::text AS rule_id,
		$4::text AS source_id,$6::timestamptz AS source_at,CASE WHEN source.source_node_id IS NOT NULL THEN selected.action_seed END AS action_seed
	FROM source CROSS JOIN unnest($7::text[],$8::text[],$12::bytea[]) selected(member_id,notification_id,action_seed)
	LEFT JOIN member_notification_preferences pref
		ON (pref.tenant_id,pref.member_id)=(source.tenant_id,selected.member_id)
	WHERE NOT ('followed_work_item'=ANY(COALESCE(pref.muted_kinds,'{}'::text[])))
		AND NOT (source.project_id=ANY(COALESCE(pref.muted_project_ids,'{}'::text[])))
		AND NOT EXISTS (SELECT 1 FROM member_follower_notifications prior
		WHERE (prior.tenant_id,prior.project_id,prior.event_id,prior.recipient_member_id)=($1,$2,$4,selected.member_id))
), ` + memberNotificationMergeCTEs + `
INSERT INTO member_follower_notifications (tenant_id,notification_id,recipient_member_id,kind,project_id,record_id,event_id,event_type,
	comment_id,source_node_id,source_node_attempt,source_flow_key,source_flow_config_revision)
SELECT delivered.tenant_id,delivered.id,delivered.recipient_member_id,delivered.kind,candidate.project_id,
	candidate.record_id,candidate.source_id,$5,NULLIF($9::text,'')::uuid,candidate.source_node_id,
	candidate.source_node_attempt,candidate.source_flow_key,candidate.source_flow_config_revision
FROM delivered_headers delivered JOIN candidates candidate
	ON (delivered.tenant_id,delivered.recipient_member_id)=(candidate.tenant_id,candidate.member_id)`
