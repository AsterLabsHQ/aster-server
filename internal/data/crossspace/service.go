// Package crossspace owns cross-space relationship governance and synchronization.
package crossspace

import (
	"database/sql"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

type (
	actor         = crossspacemodel.Actor
	scanner       = platformdb.RowScanner
	Collaborators = crossspacetx.Collaborators
)

type Service struct {
	db            *sql.DB
	collaborators Collaborators
}

func NewService(db *sql.DB, collaborators Collaborators) *Service {
	return &Service{db: db, collaborators: collaborators}
}

func invalid(code, message string) error { return errs.Invalid(code, message) }

func conflict(code, message string) error { return errs.Conflict(code, message) }

func missing(code, message string) error { return errs.NotFound(code, message) }
