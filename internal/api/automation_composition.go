package api

import (
	"database/sql"

	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/store"
)

// NewAutomationService assembles automation with workspace policy and notification commands.
func NewAutomationService(db *sql.DB) *automation.Service {
	return automation.NewService(db, store.AutomationCollaborators(NewCrossSpaceService(db).Hooks(), review.Writer(), domainsearch.Writer(), definition.RecordFlowWriter(), domainworkitem.Writer()), notification.Writer())
}
