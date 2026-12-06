package store

import (
	"context"
	"errors"

	"ones.local/backend/internal/authz"
)

// notificationInbox bridges the old HTTP Store interface until the direct
// notification adapter is mounted.
type notificationInbox interface {
	MemberNotifications(context.Context, authz.Subject, MemberNotificationQuery) (MemberNotificationPage, error)
	CountUnreadMemberNotifications(context.Context, authz.Subject, string, string) (int64, error)
	MarkMemberNotificationRead(context.Context, authz.Subject, string) (MemberNotification, error)
	MarkAllMemberNotificationsRead(context.Context, authz.Subject, string) (int64, error)
	MemberMetricDigest(context.Context, authz.Subject, string) (NotificationContent, error)
}

// WithNotificationInboxService connects the transitional Store API to the inbox.
func WithNotificationInboxService(inbox notificationInbox) StoreOption {
	return func(s *Store) { s.notificationInbox = inbox }
}

func (s *Store) inboxSubject(actor Principal) (authz.Subject, error) {
	if actor.IsApplication() {
		return authz.Subject{}, applicationOperationForbidden()
	}
	if s.notificationInbox == nil {
		return authz.Subject{}, errors.New("notification inbox service is required")
	}
	return actor.AuthorizationSubject()
}

func (s *Store) MemberMetricDigest(ctx context.Context, actor Principal, notificationID string) (NotificationContent, error) {
	subject, err := s.inboxSubject(actor)
	if err != nil {
		return NotificationContent{}, err
	}
	return s.notificationInbox.MemberMetricDigest(ctx, subject, notificationID)
}
