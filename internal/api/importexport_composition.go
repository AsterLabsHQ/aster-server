package api

import (
	"ones.local/backend/internal/app/command/importsession"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
)

// NewImportExportService assembles the production importer alongside the
// existing work-item pipeline and project events.
func NewImportExportService(tx *platformdb.TxManager, workItems *workitem.Service, hooks crossspacecontract.Hooks) *importexport.Service {
	return importsession.New(tx, workItems, NewPlanningService(tx), newProjectEvents(hooks), notification.Writer())
}
