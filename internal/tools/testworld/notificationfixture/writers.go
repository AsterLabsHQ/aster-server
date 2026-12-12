package notificationfixture

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/domain/notification"
)

func Writer() notificationcontract.Writer { return notification.Writer() }

func WriteFollowerNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationcontract.FollowerWrite, recipients []string) error {
	return notification.WriteFollowerNotificationsTx(ctx, tx, input, recipients)
}
