package data

import (
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/importsession"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewImportExportService assembles the production importer alongside the
// existing work-item pipeline and project events.
func NewImportExportService(tx *platformdb.TxManager, workItems *workitem.Service, hooks crossspacetx.Hooks) *importexport.Service {
	return importsession.New(tx, workItems, NewPlanningService(tx, nil), newProjectEvents(hooks), notification.Writer())
}
