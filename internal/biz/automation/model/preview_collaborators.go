package model

import "context"

type CollectionPreviewAudience struct {
	MemberID          string
	Administrator     bool
	ResolveRecipients func(context.Context, []string) (map[string]CollectionPreviewRecipientPlan, error)
}

type CollectionPreviewRecipientPlan struct {
	HasRecipients bool
	Resolution    []AutomationNotificationRecipientResolution
}
