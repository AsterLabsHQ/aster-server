package notification

import (
	"context"
	"database/sql"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

// WriteAutomationNotificationsTx appends inbox receipts using the caller-owned successful run.
func WriteAutomationNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationmodel.AutomationInboxWrite) error {
	notificationIDs, actionSeeds, err := newMemberNotificationAddresses(len(input.Recipients), input.NodeID != "")
	if err != nil {
		return err
	}
	if err := LockMemberNotificationRecipientsTx(ctx, tx, input.TenantID, []string{input.ProjectID}, input.Recipients); err != nil {
		return err
	}
	// The new run receipt already exists in this transaction.
	// Insert only undelivered recipients.
	_, err = tx.ExecContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT run.tenant_id,run.project_id,run.source_record_id AS record_id,run.id AS source_id,run.rule_id,
			run.processed_at AS source_at,recipient.member_id,recipient.notification_id,recipient.action_seed,
			'automation_work_item' AS kind,NULLIF($8::text,'') AS source_node_id,NULLIF($9::integer,0) AS source_node_attempt,
			CASE WHEN $8 <> '' THEN record.flow_key END AS source_flow_key,
			CASE WHEN $8 <> '' THEN record.flow_config_revision END AS source_flow_config_revision
		FROM automation_runs run
		JOIN records record ON (record.tenant_id, record.project_id, record.id) =
			(run.tenant_id, run.project_id, run.source_record_id)
		CROSS JOIN unnest($5::text[], $6::text[], $10::bytea[]) AS recipient(member_id, notification_id, action_seed)
		LEFT JOIN member_notification_preferences pref
			ON (pref.tenant_id, pref.member_id) = (run.tenant_id, recipient.member_id)
		WHERE (run.tenant_id, run.project_id, run.id, run.source_record_id) = ($1,$2,$3,$4)
			AND run.status = 'succeeded'
			AND NOT ('automation_work_item' = ANY(COALESCE(pref.muted_kinds, '{}'::text[])))
			AND NOT (run.project_id = ANY(COALESCE(pref.muted_project_ids, '{}'::text[])))
			AND NOT EXISTS (
				SELECT 1 FROM member_automation_notifications notification
				WHERE (notification.tenant_id, notification.project_id, notification.run_id, notification.recipient_member_id) =
					(run.tenant_id, run.project_id, run.id, recipient.member_id))
	), `+memberNotificationMergeCTEs+`
	INSERT INTO member_automation_notifications (tenant_id, notification_id, project_id, run_id, recipient_member_id, kind,
		notification_template, source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision)
	SELECT delivered.tenant_id,delivered.id,candidate.project_id,candidate.source_id,delivered.recipient_member_id,delivered.kind,
		$7::jsonb,candidate.source_node_id,candidate.source_node_attempt,candidate.source_flow_key,candidate.source_flow_config_revision
	FROM delivered_headers delivered JOIN candidates candidate
		ON (delivered.tenant_id,delivered.recipient_member_id)=(candidate.tenant_id,candidate.member_id)`, input.TenantID,
		input.ProjectID, input.RunID, input.RecordID, input.Recipients, notificationIDs, string(input.Template), input.NodeID, input.Attempt, actionSeeds)
	return err
}
