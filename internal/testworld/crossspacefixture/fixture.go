// Package crossspacefixture composes cross-space commands for integration tests.
package crossspacefixture

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/eventkit"
)

type Service = crossspace.Service

func New(db *sql.DB, collaborators crossspacekit.Collaborators) *Service {
	collaborators.CaptureEventAuthorizations = func(ctx context.Context, tx *sql.Tx, tenantID, eventID string, payload json.RawMessage) error {
		_, err := tx.ExecContext(ctx, eventkit.CaptureEventAuthorizationsSQL, tenantID, eventID, string(payload))
		return err
	}
	return crossspace.NewService(db, collaborators)
}
