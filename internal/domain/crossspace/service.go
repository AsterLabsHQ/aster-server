// Package crossspace owns cross-space relationship governance and synchronization.
package crossspace

import (
	"database/sql"

	"ones.local/backend/internal/contracts/crossspacecontract"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

type (
	actor         = crossspacecontract.Actor
	scanner       = platformdb.RowScanner
	Collaborators = crossspacecontract.Collaborators
)

type Service struct {
	db            *sql.DB
	collaborators Collaborators
}

func NewService(db *sql.DB, collaborators Collaborators) *Service {
	return &Service{db: db, collaborators: collaborators}
}

func invalid(code, message string) error  { return errs.Invalid(code, message) }
func conflict(code, message string) error { return errs.Conflict(code, message) }
func missing(code, message string) error  { return errs.NotFound(code, message) }
