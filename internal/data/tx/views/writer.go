package views

import (
	"context"
	"database/sql"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// Writer exposes transaction-bound writes owned by the views domain for
// definition publication in the same transaction.
type Writer interface {
	PersistProjectDetailMetricChartIDs(ctx context.Context, tx *sql.Tx, tenantID, projectID string, entries []viewsmodel.DetailMetricChartIDEntry) error
	InsertSharedProjectView(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, actorMemberID, settingsJSON string) error
	UpdateSharedProjectView(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, settingsJSON string, revision int64) error
	MarkProjectViewDeleted(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, actorMemberID string, expectedRevision int64) (int64, error)
}
