// Package definitionkit defines shared space governance contracts.
package definitioncontract

import (
	"context"
	"database/sql"
	"time"
)

type SpaceEventActor struct {
	Kind           string `json:"kind"`
	MemberID       string `json:"memberId,omitempty"`
	ApplicationID  string `json:"applicationId,omitempty"`
	InstallationID string `json:"installationId,omitempty"`
}

type SpaceEventResource struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Revision int64  `json:"revision,omitempty"`
}

// SpaceEvent carries the previously authorized event and its audit projection.
type SpaceEvent struct {
	TenantID     string
	SpaceID      string
	Type         string
	RequestID    string
	Actor        SpaceEventActor
	Resource     SpaceEventResource
	OccurredAt   time.Time
	Data         map[string]any
	AuditDetails map[string]any
}

// SpaceAuditWriter records an event in the caller's already-open transaction.
type SpaceAuditWriter func(context.Context, *sql.Tx, SpaceEvent) error
