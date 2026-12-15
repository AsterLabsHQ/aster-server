// Package planning binds the platform calendar permission check for HTTP entry points.
package planning

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
)

var ProviderSet = wire.NewSet(CalendarAuthorization)

func CalendarAuthorization(accounts *identity.Service) planning.PlatformCalendarAuthorization {
	return accounts.RequirePlatformAdminSessionTx
}
