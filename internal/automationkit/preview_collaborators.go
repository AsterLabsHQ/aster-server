package automationkit

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/eventkit"
)

// PreviewCollaborators access grants and work-item facts on the preview's read-only transaction.
type PreviewCollaborators struct {
	LoadExecution       func(context.Context, *sql.Tx, AutomationRuleRevision) (context.Context, Actor, error)
	LoadWorkItem        func(context.Context, *sql.Tx, Actor, AutomationRuleRevision, int64, string) (PreviewWorkItem, error)
	CheckGrant          func(context.Context, *sql.Tx, AutomationRuleRevision) error
	CheckChannel        func(context.Context, *sql.Tx, string, string, string) error
	CollectionAudience  func(context.Context, *sql.Tx, Actor, AutomationRuleRevision, int64) (CollectionPreviewAudience, error)
	LoadChannelReceipts func(context.Context, *sql.Tx, string, string, []AutomationRun) error
}

type PreviewWorkItem struct {
	ID, TypeID, WorkflowID, Status string
	Deadline                       func(context.Context, string, time.Time) (PreviewDeadlineProjection, error)
	Dwell                          func(context.Context, string) (*PreviewDwellProjection, error)
	Evaluate                       func(context.Context, int64) (string, error)
	DryRun                         func(PreviewSourceTrigger) (nodeID string, attempt int, run func(context.Context) ([]AutomationNotificationRecipientResolution, error))
}

type PreviewDeadlineProjection struct {
	ScheduledFor              *time.Time
	NodeID                    string
	NodeAttempt               int
	OccurrenceDate, DatePhase string
	ReasonCode                string
	Failed                    bool
}

type PreviewDwellProjection struct {
	ScheduledFor, EnteredAt time.Time
	NodeID, StatusID        string
	NodeAttempt             int
}

type PreviewSourceTrigger struct {
	Event        eventkit.SubscriptionEvent
	ScheduledFor *time.Time
	NodeID       string
	NodeAttempt  int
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
