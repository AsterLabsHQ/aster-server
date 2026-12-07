package bench

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainviews "ones.local/backend/internal/domain/views"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

func migrateBenchDB(ctx context.Context, db *sql.DB) error {
	return store.Migrate(ctx, db, planning.SeedBuiltinHolidayCalendars)
}

func newBenchNotificationService(db *sql.DB) *notification.Service {
	return api.NewNotificationService(platformdb.NewTxManager(db), notification.ChannelConfig{}, benchRegionalHolidayReader)
}

func newBenchStore(db *sql.DB, opts ...store.StoreOption) *store.Store {
	notifications := newBenchNotificationService(db)
	crossSpace := api.NewCrossSpaceService(db)
	all := make([]store.StoreOption, 0, len(opts)+8)
	all = append(all, store.WithRegionalHolidays(benchRegionalHolidayReader), store.WithNotificationWriter(notification.Writer()),
		store.WithNotificationIntentReader(notifications.NotificationActionSeedTx, notifications.CheckNotificationActionCandidateTx),
		store.WithCrossSpaceHooks(crossSpace.Hooks()),
		store.WithReviewWriter(review.Writer()),
		store.WithSpaceAuditWriter(definition.AppendSpaceEventTx),
		store.WithProjectRecordFlowWriter(definition.RecordFlowWriter()),
		store.WithSearchWriter(domainsearch.Writer()),
		store.WithViewsWriter(domainviews.Writer()),
		store.WithPlanningWriter(planning.NewDateRuleBindingsWriter(planningkit.ProjectEventWriterFunc(store.AppendPlanningProjectEventTx))))
	all = append(all, opts...)
	return store.New(db, all...)
}

func benchRegionalHolidayReader(ctx context.Context, tx *sql.Tx, region string) (*store.RegionalHolidayLookup, error) {
	lookup, err := planning.LoadRegionalHolidayLookupTx(ctx, tx, region)
	if err != nil || lookup == nil {
		return nil, err
	}
	dst := &store.RegionalHolidayLookup{
		Years: make(map[int]bool, len(lookup.Years)),
		Days:  make(map[int64]store.RegionalHolidayEntry, len(lookup.Days)),
	}
	for year, ok := range lookup.Years {
		dst.Years[year] = ok
	}
	for dayNum, entry := range lookup.Days {
		dst.Days[dayNum] = store.RegionalHolidayEntry{Working: entry.Working, Name: entry.Name}
	}
	return dst, nil
}
