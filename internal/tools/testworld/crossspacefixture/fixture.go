// Package crossspacefixture composes cross-space commands for integration tests.
package crossspacefixture

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/kernel/events"
)

type Service = crossspace.Service

func New(db *sql.DB, collaborators crossspacecontract.Collaborators) *Service {
	collaborators.CaptureEventAuthorizations = func(ctx context.Context, tx *sql.Tx, tenantID, eventID string, payload json.RawMessage) error {
		_, err := tx.ExecContext(ctx, events.CaptureEventAuthorizationsSQL, tenantID, eventID, string(payload))
		return err
	}
	return crossspace.NewService(db, collaborators)
}
