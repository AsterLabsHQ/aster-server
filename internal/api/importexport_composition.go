package api

import (
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/usecase/importsession"
)

// NewImportExportService assembles the production importer alongside the
// existing work-item pipeline and project events.
func NewImportExportService(tx *platformdb.TxManager, workItems *workitem.Service, hooks crossspacekit.Hooks) *importexport.Service {
	return importsession.New(tx, workItems, NewPlanningService(tx), newProjectEvents(hooks), notification.Writer())
}
