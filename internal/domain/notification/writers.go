package notification

import "ones.local/backend/internal/contracts/notificationcontract"

// Writer supplies the domain commands used by transactions in the composition roots.
func Writer() notificationcontract.Writer {
	return notificationcontract.Writer{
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
