package notificationfixture

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

func Writer() notificationtx.Writer { return notification.Writer() }

func WriteFollowerNotificationsTx(ctx context.Context, tx *sql.Tx, input notificationtx.FollowerWrite, recipients []string) error {
	return notification.WriteFollowerNotificationsTx(ctx, tx, input, recipients)
}
