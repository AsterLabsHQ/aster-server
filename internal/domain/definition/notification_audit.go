package definition

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/kernel/authz"
)

// AppendNotificationChannelAuditTx records a channel change in its space.
func AppendNotificationChannelAuditTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID string,
	item notificationcontract.NotificationChannel, operation string, invalidated bool,
) error {
	data := map[string]any{"kind": item.Kind, "enabled": item.Enabled, "deliveryConfigurationChanged": invalidated}
	return appendSpaceEvent(ctx, tx, Actor{Subject: subject, RequestID: requestID}, item.SpaceID, "space.notification_channel_"+operation,
		eventResource{Type: "notification_channel", ID: item.ID, Revision: item.Revision}, item.UpdatedAt, data, data)
}
