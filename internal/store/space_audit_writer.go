package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/definitionkit"
)

// WithSpaceAuditWriter connects legacy space operations to the Definition writer.
func WithSpaceAuditWriter(writer definitionkit.SpaceAuditWriter) StoreOption {
	return func(s *Store) { s.spaceAuditWriter = writer }
}

func (s *Store) appendSpaceEvent(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, eventType string, resource eventResource,
	occurredAt time.Time, data, auditDetails map[string]any) error {
	if s.spaceAuditWriter == nil {
		return errors.New("space audit writer is not configured")
	}
	eventActor := principalEventActor(actor)
	return s.spaceAuditWriter(ctx, tx, definitionkit.SpaceEvent{
		TenantID: actor.TenantID, SpaceID: spaceID, Type: eventType, RequestID: actor.RequestID,
		Actor: definitionkit.SpaceEventActor{
			Kind: eventActor.Kind, MemberID: eventActor.MemberID,
			ApplicationID: eventActor.AppID, InstallationID: eventActor.InstallationID,
		},
		Resource: definitionkit.SpaceEventResource(resource), OccurredAt: occurredAt, Data: data, AuditDetails: auditDetails,
	})
}
