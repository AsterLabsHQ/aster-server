package definition

import (
	"context"
	"database/sql"

	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
)

// SpaceAuditWriter records an event in the caller's already-open transaction.
type SpaceAuditWriter func(context.Context, *sql.Tx, definitionmodel.SpaceEvent) error
