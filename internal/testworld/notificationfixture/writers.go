package notificationfixture

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/notificationkit"
)

func Writer() notificationkit.Writer { return notification.Writer() }

func WriteFollowerNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationkit.FollowerWrite, recipients []string) error {
	return notification.WriteFollowerNotificationsTx(ctx, tx, input, recipients)
}
