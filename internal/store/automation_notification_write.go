package store

import (
	"context"
	"encoding/json"

	"ones.local/backend/internal/notificationkit"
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
	writer := notificationWriterFrom(ctx).WriteAutomationInbox
	if writer == nil {
		return errMissingNotificationWriter
	}
	return writer(ctx, access.tx, notificationkit.AutomationInboxWrite{TenantID: access.actor.TenantID, ProjectID: access.projectID,
		RunID: command.runID, RecordID: source.ID, NodeID: nodeID, Attempt: attempt, Recipients: recipients, Template: encoded})
}
