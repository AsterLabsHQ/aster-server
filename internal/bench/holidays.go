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
	domainworkitem "ones.local/backend/internal/domain/workitem"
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
	crossSpace := api.NewCrossSpaceService(db)
	planningSvc := api.NewPlanningService(platformdb.NewTxManager(db))
	all := make([]store.StoreOption, 0, len(opts)+8)
	all = append(all, store.WithRegionalHolidays(benchRegionalHolidayReader), store.WithNotificationWriter(notification.Writer()),
		store.WithCrossSpaceHooks(crossSpace.Hooks()),
		store.WithReviewWriter(review.Writer()),
		store.WithProjectRecordFlowWriter(definition.RecordFlowWriter()),
		store.WithSearchWriter(domainsearch.Writer()),
		store.WithWorkItemWriter(domainworkitem.Writer()),
		store.WithPlanningWriter(planningSvc.Writer()))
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
