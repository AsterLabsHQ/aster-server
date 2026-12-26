package definition

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

// AppendNotificationChannelAuditTx records a channel change in its space.
func AppendNotificationChannelAuditTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID string,
	item notificationmodel.NotificationChannel, operation string, invalidated bool,
) error {
	data := map[string]any{"kind": item.Kind, "enabled": item.Enabled, "deliveryConfigurationChanged": invalidated}
	return appendSpaceEvent(ctx, tx, definitionbiz.Actor{Subject: subject, RequestID: requestID}, item.SpaceID, "space.notification_channel_"+operation,
		eventResource{Type: "notification_channel", ID: item.ID, Revision: item.Revision, Name: item.Name}, item.UpdatedAt, data, data)
}
