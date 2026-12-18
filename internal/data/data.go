// Package data provides shared infrastructure for service and CLI injectors.
package data

import (
	"github.com/google/wire"
)

// ProviderSet exposes the shared pool, transaction manager and HTTP checks.
var ProviderSet = wire.NewSet(
	wire.FieldsOf(new(*Resources), "DB", "Tx"),
	NewHealthCheck, NewMemberTokenHumanCheck, NewFileLimits, NewWebhookKey,
)
