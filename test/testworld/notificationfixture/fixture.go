// Package notificationfixture connects integration tests to the notification domain.
package notificationfixture

import (
	"context"
	"database/sql"

	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	"github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
)

type (
	MemberNotification             = notificationbiz.MemberNotification
	MemberNotificationQuery        = notificationbiz.MemberNotificationQuery
	MemberNotificationPage         = notificationbiz.MemberNotificationPage
	MemberNotificationReadSnapshot = notificationbiz.MemberNotificationReadSnapshot
	MemberNotificationPreferences  = notificationbiz.MemberNotificationPreferences
	EmailPreferences               = notificationbiz.EmailNotificationPreferences
	EmailPreferencesInput          = notificationbiz.EmailNotificationPreferencesInput
	UpdatePreferencesInput         = notificationbiz.UpdateMemberNotificationPreferencesInput
	CreateNotificationChannelInput = notificationbiz.CreateNotificationChannelInput
	UpdateNotificationChannelInput = notificationbiz.UpdateNotificationChannelInput
	Service                        = notification.Service
	ChannelConfig                  = notification.ChannelConfig
	ChannelCollaborators           = notification.ChannelCollaborators
	InboxCollaborators             = notification.InboxCollaborators
	NotificationContent            = notificationbiz.NotificationContent
	NotificationContentField       = notification.NotificationContentField
	NotificationLink               = notification.NotificationLink
	NotificationNode               = notificationbiz.NotificationNode
	NotificationDue                = notificationbiz.NotificationDue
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
