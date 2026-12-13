// Package viewsfixture composes the production views domain service and
// transaction-bound writer for integration tests without coupling test
// packages to internal/data/views directly.
package viewsfixture

import (
	"database/sql"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/views"
)

type (
	Actor         = viewsmodel.Actor
	Service       = views.Service
	Collaborators = viewstx.Collaborators
	SnapshotScope = viewsmodel.SnapshotScope
)

// New constructs a views domain service wired with the production Definition
// space-audit writer, domain/search catalog title writer, and caller-provided
// collaborators.
func New(conn *sql.DB, collaborators viewstx.Collaborators) *Service {
	if collaborators.SpaceAudit == nil {
		collaborators.SpaceAudit = definition.AppendSpaceEventTx
	}
	if collaborators.CatalogSearchTitle == nil {
		collaborators.CatalogSearchTitle = viewstx.CatalogSearchTitleWriterFunc(searchdata.Writer().WriteCatalogTitle)
	}
	return views.NewService(platformdb.NewTxManager(conn), collaborators)
}

// Writer returns the transaction-bound views writer for legacy store
// publication paths in tests.
func Writer() viewstx.Writer {
	return views.Writer()
}

// PersistMetricSnapshotTx exposes snapshot persistence for storage constraint
// and concurrency integration tests.
var PersistMetricSnapshotTx = views.PersistMetricSnapshotTx
