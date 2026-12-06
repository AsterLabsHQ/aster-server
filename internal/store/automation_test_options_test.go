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
	service := automationfixture.New(db, AutomationCollaborators(repo.regionalHolidays), repo.notificationWriter)
	WithAutomationManagement(service)(repo)
	return repo
}
