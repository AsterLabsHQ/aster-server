package store

import (
	"database/sql"

	"ones.local/backend/internal/testworld/automationfixture"
	"ones.local/backend/internal/testworld/notificationfixture"
)

func NewTestAutomationStore(db *sql.DB, opts ...StoreOption) *Store {
	all := make([]StoreOption, 0, len(opts)+1)
	all = append(all, WithNotificationWriter(notificationfixture.Writer()))
	repo := New(db, append(all, opts...)...)
	WithAutomationManagement(AutomationServiceForTest(repo))(repo)
	return repo
}

// AutomationServiceForTest composes the domain alongside an existing Store fixture.
func AutomationServiceForTest(repo *Store) *automationfixture.Service {
	return automationfixture.New(repo.db, AutomationCollaborators(repo.regionalHolidays), repo.notificationWriter)
}
