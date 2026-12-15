package notification

import (
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

// AgentWriter delivers run state changes.
func AgentWriter() notificationtx.Writer {
	return notificationtx.Writer{NotifyAgentRun: notifyAgentRunTx}
}

func withEventNotifications(w notificationtx.Writer) notificationtx.Writer {
	w.AppendFollowerNotifications = AppendFollowerNotificationsTx
	w.AppendCommentMention = AppendCommentMentionNotificationsTx
	w.AppendReviewIssue = AppendReviewIssueNotificationsTx
	w.AppendRecordImport = AppendRecordImportNotificationTx
	return w
}

// ProjectEventWriter also supplies the agent that processes assignment changes.
func ProjectEventWriter() notificationtx.Writer {
	return withEventNotifications(AgentWriter())
}

// NodeConsentWriter notifies submitters when their confirmation is revoked.
func NodeConsentWriter() notificationtx.Writer {
	return notificationtx.Writer{NotifyNodeConsentRevoked: NotifyNodeConsentRevokedTx}
}

// MemberCleanupWriter overrides the project event writer in the transaction context.
func MemberCleanupWriter() notificationtx.Writer {
	return withEventNotifications(notificationtx.Writer{NotifyNodeConsentRevoked: NotifyNodeConsentRevokedTx})
}

// RuleWriter cancels pending deliveries when an HTTP rule is deleted.
func RuleWriter() notificationtx.Writer {
	return notificationtx.Writer{CancelRuleChannelDeliveries: CancelRuleChannelDeliveriesTx}
}

// Writer supplies the domain commands used by transactions in the composition roots.
func Writer() notificationtx.Writer {
	w := ProjectEventWriter()
	w.NotifyNodeConsentRevoked = NotifyNodeConsentRevokedTx
	w.EnqueueChannelDelivery = EnqueueChannelDeliveryTx
	w.CancelRuleChannelDeliveries = CancelRuleChannelDeliveriesTx
	w.WriteFollowerNotifications = WriteFollowerNotificationsTx
	w.AppendSpaceAccess = appendSpaceAccessNotificationsTx
	w.WriteAutomationInbox = WriteAutomationNotificationsTx
	w.EnqueueMetricDigestInbox = EnqueueMemberMetricDigestTx
	return w
}
