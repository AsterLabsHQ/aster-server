package store

import (
	"context"
	"encoding/json"
)

func writeAutomationNotifications(ctx context.Context, access recordAccess, source Record, recipients []string,
	template *NotificationTemplate, origin automationNotificationNodeOrigin,
) error {
	command, err := requireAutomationAction(ctx, access, source, automationSendNotification, false)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(template)
	if err != nil {
		return err
	}
	nodeID, attempt := "", 0
	if origin.nodeID != "" && origin.attempt > 0 && origin.workflowID == source.WorkflowID {
		nodeID, attempt = origin.nodeID, origin.attempt
	}
	notificationIDs, actionSeeds, err := newMemberNotificationAddresses(len(recipients), nodeID != "")
	if err != nil {
		return err
	}
	if err := lockMemberNotificationRecipients(ctx, access.tx, access.actor.TenantID, []string{access.projectID}, recipients); err != nil {
		return err
	}
	// The new run receipt already exists in this transaction.
	// Insert only undelivered recipients.
	_, err = access.tx.ExecContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT run.tenant_id,run.project_id,run.source_record_id AS record_id,run.id AS source_id,run.rule_id,
			run.processed_at AS source_at,recipient.member_id,recipient.notification_id,recipient.action_seed,
			'automation_work_item' AS kind,NULLIF($8::text,'') AS source_node_id,NULLIF($9::integer,0) AS source_node_attempt,
			CASE WHEN $8 <> '' THEN record.flow_key END AS source_flow_key,
			CASE WHEN $8 <> '' THEN record.flow_config_revision END AS source_flow_config_revision
		FROM automation_runs run
		JOIN records record ON (record.tenant_id, record.project_id, record.id) =
			(run.tenant_id, run.project_id, run.source_record_id)
		CROSS JOIN unnest($5::text[], $6::text[], $10::bytea[]) AS recipient(member_id, notification_id, action_seed)
		WHERE (run.tenant_id, run.project_id, run.id, run.source_record_id) = ($1,$2,$3,$4)
			AND run.status = 'succeeded' AND NOT EXISTS (
				SELECT 1 FROM member_automation_notifications notification
				WHERE (notification.tenant_id, notification.project_id, notification.run_id, notification.recipient_member_id) =
					(run.tenant_id, run.project_id, run.id, recipient.member_id))
	), `+memberNotificationMergeCTEs+`
	INSERT INTO member_automation_notifications (tenant_id, notification_id, project_id, run_id, recipient_member_id, kind,
		notification_template, source_node_id, source_node_attempt, source_flow_key, source_flow_config_revision)
	SELECT delivered.tenant_id,delivered.id,candidate.project_id,candidate.source_id,delivered.recipient_member_id,delivered.kind,
		$7::jsonb,candidate.source_node_id,candidate.source_node_attempt,candidate.source_flow_key,candidate.source_flow_config_revision
	FROM delivered_headers delivered JOIN candidates candidate
		ON (delivered.tenant_id,delivered.recipient_member_id)=(candidate.tenant_id,candidate.member_id)`, access.actor.TenantID,
		access.projectID, command.runID, source.ID, recipients, notificationIDs, string(encoded), nodeID, attempt, actionSeeds)
	return err
}
