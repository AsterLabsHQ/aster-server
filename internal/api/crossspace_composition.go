package api

import (
	"database/sql"

	"ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/store"
)

// NewCrossSpaceService assembles the cross-space domain with workspace policy.
func NewCrossSpaceService(db *sql.DB) *crossspace.Service {
	return crossspace.NewService(db, store.CrossSpaceCollaborators())
}
