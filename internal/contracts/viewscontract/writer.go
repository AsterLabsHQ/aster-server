package viewscontract

import (
	"context"
	"database/sql"
)

// DetailMetricChartIDEntry binds one work-item type detail chart key to its
// allocated persistent UUIDv7 identifier. The definition publisher captures
// candidate bindings, and the registry keeps the IDs of surviving operands.
type DetailMetricChartIDEntry struct {
	TypeID       string
	ChartKey     string
	ID           string
	ColumnIDs    []string
	FilterLabels map[string]map[string]bool
	Bindings     ColumnBindings
}

// Writer exposes transaction-bound writes owned by the views domain for
// definition publication flows that still execute inside legacy store.
type Writer interface {
	PersistProjectDetailMetricChartIDs(ctx context.Context, tx *sql.Tx, tenantID, projectID string, entries []DetailMetricChartIDEntry) error
	InsertSharedProjectView(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, actorMemberID, settingsJSON string) error
	UpdateSharedProjectView(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, settingsJSON string, revision int64) error
	MarkProjectViewDeleted(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, actorMemberID string, expectedRevision int64) (int64, error)
}
