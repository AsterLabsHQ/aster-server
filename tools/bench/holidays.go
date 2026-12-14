package bench

import (
	"context"
	"database/sql"

	providers "github.com/AsterLabsHQ/aster-server/internal/data"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
)

func migrateBenchDB(ctx context.Context, db *sql.DB) error {
	return schema.Migrate(ctx, db, planning.SeedBuiltinHolidayCalendars)
}

func newBenchNotificationService(db *sql.DB) *notification.Service {
	tx := platformdb.NewTxManager(db)
	workItems := providers.NewWorkItemService(tx, providers.NewCrossSpaceService(db).Hooks())
	return projectproviders.NewNotificationService(tx, notification.ChannelConfig{}, planning.LoadRegionalHolidayLookupTx, workItems.Pipeline())
}
