package api

import (
	"database/sql"

	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/store"
)

// NewAutomationService assembles automation with workspace policy and notification commands.
func NewAutomationService(db *sql.DB, holidays store.RegionalHolidayReader) *automation.Service {
	return automation.NewService(db, store.AutomationCollaborators(holidays), notification.Writer())
}
