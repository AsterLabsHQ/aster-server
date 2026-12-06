package store

import (
	"context"
	"ones.local/backend/internal/notificationkit"
)

// ValidMemberNotificationKind reports whether the inbox can filter on a kind.
func ValidMemberNotificationKind(kind string) bool {
	return notificationkit.ValidMemberNotificationKind(kind)
}

func (s *Store) CountUnreadMemberNotifications(ctx context.Context, actor Principal, projectID, kind string) (int64, error) {
	subject, err := s.inboxSubject(actor)
	if err != nil {
		return 0, err
	}
	return s.notificationInbox.CountUnreadMemberNotifications(ctx, subject, projectID, kind)
}
