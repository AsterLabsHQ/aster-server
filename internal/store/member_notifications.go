package store

import (
	"context"

	"ones.local/backend/internal/notificationkit"
)

type (
	MemberNotification      = notificationkit.MemberNotification
	MemberNotificationQuery = notificationkit.MemberNotificationQuery
	MemberNotificationPage  = notificationkit.MemberNotificationPage
)

func (s *Store) MemberNotifications(ctx context.Context, actor Principal, query MemberNotificationQuery) (MemberNotificationPage, error) {
	subject, err := s.inboxSubject(actor)
	if err != nil {
		return MemberNotificationPage{}, err
	}
	return s.notificationInbox.MemberNotifications(ctx, subject, query)
}

func (s *Store) MarkMemberNotificationRead(ctx context.Context, actor Principal, notificationID string) (MemberNotification, error) {
	subject, err := s.inboxSubject(actor)
	if err != nil {
		return MemberNotification{}, err
	}
	return s.notificationInbox.MarkMemberNotificationRead(ctx, subject, notificationID)
}

func (s *Store) MarkAllMemberNotificationsRead(ctx context.Context, actor Principal, projectID string) (int64, error) {
	subject, err := s.inboxSubject(actor)
	if err != nil {
		return 0, err
	}
	return s.notificationInbox.MarkAllMemberNotificationsRead(ctx, subject, projectID)
}

func memberNotificationMissing() error {
	return missing("member_notification_not_found", "通知不存在或无法访问")
}
