package store

import (
	"context"
	"encoding/json"
)

func writeAutomationNotifications(ctx context.Context, access recordAccess, source Record, recipients []string,
	template *NotificationTemplate, origin automationNotificationNodeOrigin,
) error {
	encoded, err := json.Marshal(template)
	if err != nil {
		return err
	}
	notificationIDs := make([]string, len(recipients))
	for i := range notificationIDs {
		id, err := newSystemID()
		if err != nil {
			return err
		}
		notificationIDs[i] = id
	}
	nodeID, attempt := "", 0
	if origin.nodeID != "" && origin.attempt > 0 && origin.workflowID == source.WorkflowID {
		nodeID, attempt = origin.nodeID, origin.attempt
	}
	// The worker holds the project lock and the new run receipt already
	// exists inside this transaction. Insert only undelivered recipients.
	_, err = access.tx.ExecContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT run.tenant_id, run.project_id, run.id AS run_id, run.processed_at,
			recipient.member_id, recipient.notification_id, record.flow_key, record.flow_config_revision
		FROM automation_runs run
		JOIN records record ON (record.tenant_id, record.project_id, record.id) =
			(run.tenant_id, run.project_id, run.source_record_id)
		CROSS JOIN unnest($5::text[], $6::text[]) AS recipient(member_id, notification_id)
		WHERE (run.tenant_id, run.project_id, run.id, run.source_record_id) = ($1,$2,$3,$4)
			AND run.status = 'succeeded' AND NOT EXISTS (
				SELECT 1 FROM member_automation_notifications notification
				WHERE (notification.tenant_id, notification.project_id, notification.run_id, notification.recipient_member_id) =
					(run.tenant_id, run.project_id, run.id, recipient.member_id))
	), inserted AS (
		INSERT INTO member_notifications (tenant_id, id, recipient_member_id, kind, created_at)
		SELECT tenant_id, notification_id, member_id, 'automation_work_item', processed_at FROM candidates
		RETURNING tenant_id, id, recipient_member_id, kind
	)
	INSERT INTO member_automation_notifications (tenant_id, notification_id, project_id, run_id, recipient_member_id, kind,
		notification_template, source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision)
	SELECT inserted.tenant_id, inserted.id, candidates.project_id, candidates.run_id, inserted.recipient_member_id, inserted.kind,
		$7::jsonb, NULLIF($8::text, ''), NULLIF($9::integer, 0),
		CASE WHEN $8 <> '' THEN candidates.flow_key END,
		CASE WHEN $8 <> '' THEN candidates.flow_config_revision END
	FROM inserted JOIN candidates
		ON (inserted.tenant_id, inserted.id) = (candidates.tenant_id, candidates.notification_id)`, access.actor.TenantID,
		access.projectID, access.actor.automation.runID, source.ID, recipients, notificationIDs, string(encoded), nodeID, attempt)
	return err
}
