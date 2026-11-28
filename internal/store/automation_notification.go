package store

import (
	"context"
	"unicode/utf8"
)

const (
	automationSendNotification                   = "send_notification"
	automationNotificationRecordAssignees        = "record_assignees"
	automationNotificationNodeAssignees          = "node_assignees"
	automationNotificationNoRecipientsCode       = "automation_notification_no_recipients"
	automationNotificationSourceNodeMismatchCode = "automation_notification_source_node_mismatch"
)

func validateAutomationNotificationAction(trigger AutomationTrigger, action AutomationAction) error {
	if !utf8.ValidString(action.Message) || !configText(action.Message, 500) {
		return invalidAutomationDefinition("通知消息须为 1 至 500 字的纯文本")
	}
	if action.TypeID != "" || action.Title != "" || action.Values != nil ||
		action.WorkflowID != "" || action.FromStatusID != "" || action.ToStatusID != "" {
		return invalidAutomationDefinition("发送通知动作仅填写收件人和消息")
	}
	switch action.Recipient {
	case automationNotificationRecordAssignees:
		return nil
	case automationNotificationNodeAssignees:
		return validateAutomationNotificationNodeTrigger(trigger)
	default:
		return invalidAutomationDefinition("请选择工作项执行人或节点负责人作为通知收件人")
	}
}

func applyAutomationNotification(ctx context.Context, access recordAccess, source Record, action AutomationAction,
	origin automationNotificationNodeOrigin, dryRun bool,
) error {
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil {
		return err
	}
	var recipients []string
	var err error
	noRecipients := "当前工作项没有可接收通知的执行人"
	switch action.Recipient {
	case automationNotificationNodeAssignees:
		recipients, err = automationNotificationNodeRecipients(ctx, access, source, origin)
		noRecipients = "当前节点没有可接收通知的负责人"
	case automationNotificationRecordAssignees:
		recipients, err = automationNotificationRecipients(ctx, access, source.ID)
	default:
		return invalidAutomationDefinition("请选择工作项执行人或节点负责人作为通知收件人")
	}
	if err != nil {
		return err
	}
	if len(recipients) == 0 {
		return conflict(automationNotificationNoRecipientsCode, noRecipients)
	}
	if dryRun {
		return nil
	}
	return writeAutomationNotifications(ctx, access, source.ID, recipients, action.Message)
}

// Both delivery and collection preview use the current direct assignees who
// are active members and can read the outer work item.
var automationNotificationRecordRecipientsSQL = `SELECT assignee.member_id FROM record_assignees assignee
		JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=
			(assignee.tenant_id,assignee.project_id,assignee.member_id)
		JOIN tenant_members recipient ON (recipient.tenant_id,recipient.id)=(assignee.tenant_id,assignee.member_id)
		WHERE (assignee.tenant_id,assignee.project_id,assignee.record_id)=(record.tenant_id,record.project_id,record.id)
			AND record.archived_at IS NULL AND recipient.disabled_at IS NULL
			AND ` + recordVisibilitySQL("record", "recipient.id", "membership.role='admin'")

func automationNotificationRecipients(ctx context.Context, access recordAccess, recordID string) ([]string, error) {
	return queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var memberID string
		err := row.Scan(&memberID)
		return memberID, err
	}, `SELECT eligible.member_id FROM records record
		CROSS JOIN LATERAL (`+automationNotificationRecordRecipientsSQL+`) eligible
		WHERE (record.tenant_id,record.project_id,record.id)=($1,$2,$3)
		ORDER BY eligible.member_id COLLATE "C"`, access.actor.TenantID, access.projectID, recordID)
}

// Collection preview passes only the bounded sample of visible work-item IDs.
func automationNotificationEligibleRecordIDs(ctx context.Context, access recordAccess, recordIDs []string) (map[string]bool, error) {
	eligible := make(map[string]bool, len(recordIDs))
	if len(recordIDs) == 0 {
		return eligible, nil
	}
	ids, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var recordID string
		err := row.Scan(&recordID)
		return recordID, err
	}, `SELECT record.id FROM records record
		WHERE (record.tenant_id,record.project_id)=($1,$2) AND record.id=ANY($3::uuid[])
			AND EXISTS (`+automationNotificationRecordRecipientsSQL+`)`, access.actor.TenantID, access.projectID, recordIDs)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		eligible[id] = true
	}
	return eligible, nil
}

func writeAutomationNotifications(ctx context.Context, access recordAccess, recordID string, recipients []string, message string) error {
	// The worker holds the project lock and the new run receipt already
	// exists inside this transaction. Insert headers only for recipients
	// without a typed receipt so replay cannot leave orphan headers.
	_, err := access.tx.ExecContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT run.tenant_id,run.project_id,run.id AS run_id,run.processed_at,recipient.member_id,
			gen_random_uuid()::text AS notification_id
		FROM automation_runs run CROSS JOIN unnest($5::text[]) AS recipient(member_id)
		WHERE (run.tenant_id,run.project_id,run.id,run.source_record_id)=($1,$2,$3,$4)
			AND run.status='succeeded' AND NOT EXISTS (
				SELECT 1 FROM member_automation_notifications notification
				WHERE (notification.tenant_id,notification.project_id,notification.run_id,notification.recipient_member_id)=
					(run.tenant_id,run.project_id,run.id,recipient.member_id))
	), inserted AS (
		INSERT INTO member_notifications (tenant_id,id,recipient_member_id,kind,created_at)
		SELECT tenant_id,notification_id,member_id,'automation_work_item',processed_at FROM candidates
		RETURNING tenant_id,id,recipient_member_id,kind
	)
	INSERT INTO member_automation_notifications (tenant_id,notification_id,project_id,run_id,recipient_member_id,kind,message)
	SELECT inserted.tenant_id,inserted.id,candidates.project_id,candidates.run_id,inserted.recipient_member_id,inserted.kind,$6
	FROM inserted JOIN candidates
		ON (inserted.tenant_id,inserted.id)=(candidates.tenant_id,candidates.notification_id)`, access.actor.TenantID,
		access.projectID, access.actor.automation.runID, recordID, recipients, message)
	return err
}
