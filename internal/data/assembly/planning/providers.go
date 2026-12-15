// Package planning assembles the planning HTTP service and calendar importer.
package planning

import (
	"github.com/google/wire"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
)

var ProviderSet = wire.NewSet(CalendarAuthorization, NewHolidayImporter)

func CalendarAuthorization(accounts *identity.Service) planning.PlatformCalendarAuthorization {
	return accounts.RequirePlatformAdminSessionTx
}

func NewHolidayImporter(tx *platformdb.TxManager) *planning.HolidayCalendarService {
	return planning.NewHolidayCalendarService(tx, nil)
}
