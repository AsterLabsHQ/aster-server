// Package viewsfixture composes the production views domain service and
// transaction-bound writer for integration tests without coupling test
// packages to internal/domain/views directly.
package viewsfixture

import (
	"database/sql"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/domain/definition"
	domainsearch "ones.local/backend/internal/domain/search"
	"ones.local/backend/internal/domain/views"
	platformdb "ones.local/backend/internal/platform/db"
)

type (
	Actor         = viewscontract.Actor
	Service       = views.Service
	Collaborators = viewscontract.Collaborators
	SnapshotScope = viewscontract.SnapshotScope
)

// New constructs a views domain service wired with the production Definition
// space-audit writer, domain/search catalog title writer, and caller-provided
// collaborators.
func New(conn *sql.DB, collaborators viewscontract.Collaborators) *Service {
	if collaborators.SpaceAudit == nil {
		collaborators.SpaceAudit = definition.AppendSpaceEventTx
	}
	if collaborators.CatalogSearchTitle == nil {
		collaborators.CatalogSearchTitle = viewscontract.CatalogSearchTitleWriterFunc(domainsearch.Writer().WriteCatalogTitle)
	}
	return views.NewService(platformdb.NewTxManager(conn), collaborators)
}

// Writer returns the transaction-bound views writer for legacy store
// publication paths in tests.
func Writer() viewscontract.Writer {
	return views.Writer()
}

// PersistMetricSnapshotTx exposes snapshot persistence for storage constraint
// and concurrency integration tests.
var PersistMetricSnapshotTx = views.PersistMetricSnapshotTx
