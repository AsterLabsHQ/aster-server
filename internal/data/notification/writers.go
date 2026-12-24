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
	w.AppendWorkItemAssigned = AppendWorkItemAssignedNotificationsTx
	w.AppendWorkItemNodeAssigned = AppendWorkItemNodeAssignedNotificationsTx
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

// MemberCleanupWriter handles assignment, role and node changes on project removal.
func MemberCleanupWriter() notificationtx.Writer {
	w := AgentWriter()
	w.AppendFollowerNotifications = AppendFollowerNotificationsTx
	return w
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
