package bench

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/planning"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/schema"
)

func migrateBenchDB(ctx context.Context, db *sql.DB) error {
	return schema.Migrate(ctx, db, planning.SeedBuiltinHolidayCalendars)
}

func newBenchNotificationService(db *sql.DB) *notification.Service {
	tx := platformdb.NewTxManager(db)
	workItems := api.NewWorkItemService(tx, api.NewCrossSpaceService(db).Hooks())
	return api.NewNotificationService(tx, notification.ChannelConfig{}, planning.LoadRegionalHolidayLookupTx, workItems.Pipeline())
}
