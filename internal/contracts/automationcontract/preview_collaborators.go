package automationcontract

import (
	"context"
	"database/sql"
)

// PreviewCollaborators access grants and work-item facts on the preview's read-only transaction.
type PreviewCollaborators struct {
	CheckGrant          func(context.Context, *sql.Tx, AutomationRuleRevision) error
	CheckChannel        func(context.Context, *sql.Tx, string, string, string) error
	CollectionAudience  func(context.Context, *sql.Tx, Actor, AutomationRuleRevision, int64) (CollectionPreviewAudience, error)
	LoadChannelReceipts func(context.Context, *sql.Tx, string, string, []AutomationRun) error
}

type CollectionPreviewAudience struct {
	MemberID          string
	Administrator     bool
	ResolveRecipients func(context.Context, []string) (map[string]CollectionPreviewRecipientPlan, error)
}

type CollectionPreviewRecipientPlan struct {
	HasRecipients bool
	Resolution    []AutomationNotificationRecipientResolution
}
