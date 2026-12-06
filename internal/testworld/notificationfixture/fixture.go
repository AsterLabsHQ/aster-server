// Package notificationfixture connects integration tests to the notification domain.
package notificationfixture

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/domain/notification"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/webhook"
)

type (
	Service                  = notification.Service
	ChannelConfig            = notification.ChannelConfig
	ChannelCollaborators     = notification.ChannelCollaborators
	NotificationContent      = notification.NotificationContent
	NotificationContentField = notification.NotificationContentField
	NotificationLink         = notification.NotificationLink
)

func NewChannelConfig(signingKey []byte, workItemURL string) (ChannelConfig, error) {
	return notification.NewChannelConfig(signingKey, workItemURL)
}

func New(conn *sql.DB, config ChannelConfig, collaborators ChannelCollaborators) *Service {
	return notification.NewService(platformdb.NewTxManager(conn), config, collaborators)
}

func EnqueueChannelDeliveryTx(ctx context.Context, tx *sql.Tx, delivery notification.ChannelDelivery) error {
	return notification.EnqueueChannelDeliveryTx(ctx, tx, delivery)
}

func CancelRuleChannelDeliveriesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, ruleID string) error {
	return notification.CancelRuleChannelDeliveriesTx(ctx, tx, tenantID, projectID, ruleID)
}

type SenderFunc func(context.Context, string, string, []byte, string, NotificationContent) webhook.DeliveryResult

func (send SenderFunc) SendNotificationChannel(ctx context.Context, kind, endpoint string, secret []byte, deliveryID string,
	content NotificationContent,
) webhook.DeliveryResult {
	return send(ctx, kind, endpoint, secret, deliveryID, content)
}
