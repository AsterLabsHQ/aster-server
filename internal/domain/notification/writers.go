package notification

import "ones.local/backend/internal/notificationkit"

// Writer supplies the domain commands used by transactions in the composition roots.
func Writer() notificationkit.Writer {
	return notificationkit.Writer{
		EnqueueChannelDelivery:      EnqueueChannelDeliveryTx,
		CancelRuleChannelDeliveries: CancelRuleChannelDeliveriesTx,
		AppendFollowerNotifications: AppendFollowerNotificationsTx,
		WriteFollowerNotifications:  WriteFollowerNotificationsTx,
		NotifyNodeConsentRevoked:    NotifyNodeConsentRevokedTx,
		NotifyAgentRun:              notifyAgentRunTx,
		AppendCommentMention:        AppendCommentMentionNotificationsTx,
		AppendReviewIssue:           AppendReviewIssueNotificationsTx,
		AppendRecordImport:          AppendRecordImportNotificationTx,
		AppendSpaceAccess:           appendSpaceAccessNotificationsTx,
		WriteAutomationInbox:        WriteAutomationNotificationsTx,
		EnqueueMetricDigestInbox:    EnqueueMemberMetricDigestTx,
	}
}
