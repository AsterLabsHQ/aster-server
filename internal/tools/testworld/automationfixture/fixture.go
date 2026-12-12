// Package automationfixture connects integration tests to the automation domain.
package automationfixture

import (
	"database/sql"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/domain/automation"
)

type Service = automation.Service

var (
	RefreshRecordDatesTx   = automation.Writer().RefreshRecordDatesTx
	RefreshPlanNodeDatesTx = automation.Writer().RefreshPlanNodeDatesTx
)

func New(db *sql.DB, collaborators automationcontract.Collaborators, writer notificationcontract.Writer) *Service {
	return automation.NewService(db, collaborators, writer)
}
