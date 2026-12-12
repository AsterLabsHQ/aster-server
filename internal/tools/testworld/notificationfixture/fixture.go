// Package notificationfixture connects integration tests to the notification domain.
package notificationfixture

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/domain/notification"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/webhook"
)

type (
	MemberNotification             = notification.MemberNotification
	MemberNotificationQuery        = notification.MemberNotificationQuery
	MemberNotificationPage         = notification.MemberNotificationPage
	MemberNotificationReadSnapshot = notification.MemberNotificationReadSnapshot
	CreateNotificationChannelInput = notification.CreateNotificationChannelInput
	UpdateNotificationChannelInput = notification.UpdateNotificationChannelInput
	Service                        = notification.Service
	ChannelConfig                  = notification.ChannelConfig
	ChannelCollaborators           = notification.ChannelCollaborators
	InboxCollaborators             = notification.InboxCollaborators
	NotificationContent            = notification.NotificationContent
	NotificationContentField       = notification.NotificationContentField
	NotificationLink               = notification.NotificationLink
)

func NewChannelConfig(signingKey []byte, workItemURL string) (ChannelConfig, error) {
	return notification.NewChannelConfig(signingKey, workItemURL)
}

func New(conn *sql.DB, config ChannelConfig, collaborators ChannelCollaborators) *Service {
	return notification.NewService(platformdb.NewTxManager(conn), config, collaborators)
}

func LockMemberNotificationRecipientsTx(ctx context.Context, tx *sql.Tx, tenantID string, projectIDs, memberIDs []string) error {
	return notification.LockMemberNotificationRecipientsTx(ctx, tx, tenantID, projectIDs, memberIDs)
}

type SenderFunc func(context.Context, string, string, []byte, string, NotificationContent) webhook.DeliveryResult

func (send SenderFunc) SendNotificationChannel(ctx context.Context, kind, endpoint string, secret []byte, deliveryID string,
	content NotificationContent,
) webhook.DeliveryResult {
	return send(ctx, kind, endpoint, secret, deliveryID, content)
}
