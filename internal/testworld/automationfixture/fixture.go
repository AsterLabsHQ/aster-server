// Package automationfixture connects integration tests to the automation domain.
package automationfixture

import (
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/notificationkit"
)

type Service = automation.Service

var (
	RefreshRecordDatesTx   = automation.Writer().RefreshRecordDatesTx
	RefreshPlanNodeDatesTx = automation.Writer().RefreshPlanNodeDatesTx
)

func New(db *sql.DB, collaborators automationkit.Collaborators, writer notificationkit.Writer) *Service {
	return automation.NewService(db, collaborators, writer)
}
