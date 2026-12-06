package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/notificationkit"
)

type NotificationChannelDeliveryReceipt struct {
	ID             string     `json:"id"`
	ChannelID      string     `json:"channelId"`
	ChannelKind    string     `json:"channelKind"`
	Status         string     `json:"status"`
	AttemptCount   int        `json:"attemptCount"`
	LastStatusCode int        `json:"lastStatusCode,omitempty"`
	FailureReason  string     `json:"failureReason,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	LastAttemptAt  *time.Time `json:"lastAttemptAt,omitempty"`
	NextAttemptAt  *time.Time `json:"nextAttemptAt,omitempty"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
}

type notificationChannelEnqueuer func(context.Context, *sql.Tx, notificationkit.ChannelDelivery) error
type notificationChannelCanceler func(context.Context, *sql.Tx, string, string, string) error
type notificationChannelWriterKey struct{}

// WithNotificationChannelWriter supplies channel commands for automation's existing transactions.
func WithNotificationChannelWriter(enqueue notificationChannelEnqueuer, cancel notificationChannelCanceler) StoreOption {
	return func(s *Store) {
		s.enqueueChannelDelivery = enqueue
		s.cancelRuleChannelDeliveries = cancel
	}
}

func (s *Store) withNotificationChannelWriter(ctx context.Context) context.Context {
	if s.enqueueChannelDelivery == nil {
		return ctx
	}
	return context.WithValue(ctx, notificationChannelWriterKey{}, s.enqueueChannelDelivery)
}

var errMissingNotificationChannelWriter = errors.New("notification channel writer is required")

func enqueueNotificationChannelDelivery(ctx context.Context, access recordAccess, source Record, action AutomationAction, dryRun bool) error {
	command, err := requireAutomationAction(ctx, access, source, automationSendChannelMessage, dryRun)
	if err != nil || command.action.ChannelID != action.ChannelID {
		return automationAuthorityUnavailable()
	}
	reference, err := requireProjectNotificationChannel(ctx, access.tx, access.actor.TenantID, access.projectID, action.ChannelID, !dryRun)
	if err != nil {
		return err
	}
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil || dryRun {
		return err
	}
	metadata, err := json.Marshal(action.NotificationTemplate)
	if err != nil {
		return err
	}
	enqueue, _ := ctx.Value(notificationChannelWriterKey{}).(notificationChannelEnqueuer)
	if enqueue == nil {
		return errMissingNotificationChannelWriter
	}
	return enqueue(ctx, access.tx, notificationkit.ChannelDelivery{
		TenantID: access.actor.TenantID, ProjectID: access.projectID, RunID: command.runID, RecordID: source.ID,
		SpaceID: reference.spaceID, ChannelID: action.ChannelID, ChannelKind: reference.kind,
		Generation: reference.generation, Template: metadata,
	})
}

func (s *Store) enqueueChannelMetricDigest(ctx context.Context, tx *sql.Tx, rule automationRuleRevision, runID string) error {
	reference, err := requireProjectNotificationChannel(ctx, tx, rule.TenantID, rule.ProjectID, rule.Action.ChannelID, true)
	if err != nil {
		return err
	}
	if s.enqueueChannelDelivery == nil {
		return errMissingNotificationChannelWriter
	}
	return s.enqueueChannelDelivery(ctx, tx, notificationkit.ChannelDelivery{
		TenantID: rule.TenantID, ProjectID: rule.ProjectID, RunID: runID,
		SpaceID: reference.spaceID, ChannelID: rule.Action.ChannelID, ChannelKind: reference.kind, Generation: reference.generation,
	})
}
