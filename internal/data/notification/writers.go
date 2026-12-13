package notification

import (
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

// Writer supplies the domain commands used by transactions in the composition roots.
func Writer() notificationtx.Writer {
	return notificationtx.Writer{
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
