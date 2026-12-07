package api

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
)

// NewCrossSpaceService assembles the cross-space domain with workspace policy.
func NewCrossSpaceService(db *sql.DB) *crossspace.Service {
	collaborators := store.CrossSpaceCollaborators(notification.Writer(), review.Writer(), domainsearch.Writer(), definition.RecordFlowWriter(), domainworkitem.Writer())
	collaborators.CaptureEventAuthorizations = func(ctx context.Context, tx *sql.Tx, tenantID, eventID string, payload json.RawMessage) error {
		_, err := tx.ExecContext(ctx, eventkit.CaptureEventAuthorizationsSQL, tenantID, eventID, string(payload))
		return err
	}
	return crossspace.NewService(db, collaborators)
}
