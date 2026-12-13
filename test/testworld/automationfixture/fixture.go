// Package automationfixture connects integration tests to the automation domain.
package automationfixture

import (
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

type Service = automation.Service

var (
	RefreshRecordDatesTx   = automation.Writer().RefreshRecordDatesTx
	RefreshPlanNodeDatesTx = automation.Writer().RefreshPlanNodeDatesTx
)

func New(db *sql.DB, collaborators automationtx.Collaborators, writer notificationtx.Writer) *Service {
	return automation.NewService(db, collaborators, writer)
}
