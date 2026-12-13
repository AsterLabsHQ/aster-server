// Package crossspacefixture composes cross-space commands for integration tests.
package crossspacefixture

import (
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace/snapshot"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

type Service = crossspace.Service

func New(db *sql.DB, collaborators crossspacetx.Collaborators) *Service {
	collaborators.CaptureEventAuthorizations = snapshot.CaptureAuthorizations
	return crossspace.NewService(db, collaborators)
}
