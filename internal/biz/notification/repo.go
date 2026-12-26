package notification

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// Repo defines the notification operations.
type Repo interface {
	MemberNotifications(context.Context, authz.Subject, MemberNotificationQuery) (MemberNotificationPage, error)
	MemberMetricDigest(context.Context, authz.Subject, string) (NotificationContent, error)
	CountUnreadMemberNotifications(context.Context, authz.Subject, string, string) (int64, error)
	MarkMemberNotificationRead(context.Context, authz.Subject, string, int) (MemberNotification, error)
	MarkMemberNotificationsRead(context.Context, authz.Subject, string, []MemberNotificationReadSnapshot) (int64, error)
	MemberNotificationPreferences(context.Context, authz.Subject) (MemberNotificationPreferences, error)
	UpdateMemberNotificationPreferences(context.Context, authz.Subject, UpdateMemberNotificationPreferencesInput) (MemberNotificationPreferences, error)
	ListSpaceNotificationChannels(context.Context, authz.Subject, string) ([]NotificationChannel, error)
	GetSpaceNotificationChannel(context.Context, authz.Subject, string, string) (NotificationChannel, error)
	CreateSpaceNotificationChannel(context.Context, authz.Subject, string, string, CreateNotificationChannelInput) (NotificationChannelResult, error)
	UpdateSpaceNotificationChannel(context.Context, authz.Subject, string, string, string, UpdateNotificationChannelInput) (NotificationChannelResult, error)
	DeleteSpaceNotificationChannel(context.Context, authz.Subject, string, string, string, int64) error
	ListProjectNotificationChannels(context.Context, authz.Subject, string) ([]NotificationChannelChoice, error)
}
