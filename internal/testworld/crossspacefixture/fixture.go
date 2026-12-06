// Package crossspacefixture composes cross-space commands for integration tests.
package crossspacefixture

import (
	"database/sql"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/crossspace"
)

type Service = crossspace.Service

func New(db *sql.DB, collaborators crossspacekit.Collaborators) *Service {
	return crossspace.NewService(db, collaborators)
}
