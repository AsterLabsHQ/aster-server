package workitem

import (
	"github.com/AsterLabsHQ/aster-server/internal/data"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/importsession"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewImportExportService assembles the production importer alongside the
// existing work-item pipeline and project events.
func NewImportExportService(tx *platformdb.TxManager, workItems *workitem.Service, hooks crossspacetx.Hooks) *importexport.Service {
	notifications := notification.Writer()
	return importsession.New(tx, workItems, data.NewPlanningService(tx, nil), projectevents.NewWriter(hooks, notifications), notifications)
}

func NewImportRepo(tx *platformdb.TxManager, items *workitem.Service, plans *planning.Service, hooks crossspacetx.Hooks) *importexport.Service {
	notifications := notification.Writer()
	return importsession.New(tx, items, plans, projectevents.NewWriter(hooks, notifications), notifications)
}
