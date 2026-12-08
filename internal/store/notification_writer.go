package store

import (
	"context"

	"ones.local/backend/internal/notificationkit"
)

type notificationWriterKey struct{}

// WithNotificationWriter injects notification commands that use the caller transaction.
func WithNotificationWriter(writer notificationkit.Writer) StoreOption {
	return func(s *Store) { s.notificationWriter = writer }
}

func (s *Store) withNotificationWriter(ctx context.Context) context.Context {
	return s.withPlanningWriter(s.withWorkItemWriter(s.withProjectRecordFlowWriter(s.withReviewWriter(s.withSearchWriter(s.withCrossSpaceHooks(context.WithValue(ctx, notificationWriterKey{}, s.notificationWriter)))))))
}

func notificationWriterFrom(ctx context.Context) notificationkit.Writer {
	if writer, ok := ctx.Value(notificationWriterKey{}).(notificationkit.Writer); ok {
		return writer
	}
	writer, _ := notificationkit.WriterFrom(ctx)
	return writer
}

func notificationEvent(event eventEnvelope) notificationkit.NotificationEvent {
	return notificationkit.NotificationEvent{ID: event.EventID, Type: event.Type, TenantID: event.TenantID,
		ProjectID: event.ProjectID, ActorMemberID: event.Actor.MemberID, OccurredAt: event.OccurredAt}
}
