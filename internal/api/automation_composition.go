package api

import (
	"database/sql"

	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/notification"
	domainsearch "ones.local/backend/internal/domain/search"
	"ones.local/backend/internal/store"
)

// NewAutomationService assembles automation with workspace policy and notification commands.
func NewAutomationService(db *sql.DB) *automation.Service {
	return automation.NewService(db, store.AutomationCollaborators(NewCrossSpaceService(db).Hooks(), domainsearch.Writer()), notification.Writer())
}
