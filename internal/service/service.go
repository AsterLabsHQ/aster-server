// Package service provides the adapters between HTTP and the business ports.
package service

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/service/automation"
	"github.com/AsterLabsHQ/aster-server/internal/service/crossspace"
)

// ProviderSet adapts the domain operations that require caller translation.
var ProviderSet = wire.NewSet(automation.NewService, crossspace.NewService)
