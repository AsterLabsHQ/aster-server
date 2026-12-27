package definition

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// EventPolicy selects only the fields referenced by one event endpoint.
// A missing definition leaves Type empty.
type EventPolicy struct {
	ProjectID, TypeID string
	Fields            []string
	Type              event.TypeFacts
	SpaceID           string
}

type EventPolicies func(context.Context, *sql.Tx, string, []EventPolicy) error
