package bench

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/store"
)

func migrateBenchDB(ctx context.Context, db *sql.DB) error {
	return store.Migrate(ctx, db, planning.SeedBuiltinHolidayCalendars)
}

func newBenchStore(db *sql.DB, opts ...store.StoreOption) *store.Store {
	all := make([]store.StoreOption, 0, len(opts)+2)
	all = append(all, store.WithRegionalHolidays(benchRegionalHolidayReader),
		store.WithNotificationChannelWriter(notification.EnqueueChannelDeliveryTx, notification.CancelRuleChannelDeliveriesTx))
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
