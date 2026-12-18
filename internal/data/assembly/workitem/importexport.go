package workitem

import (
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/importsession"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func NewImportRepo(tx *platformdb.TxManager, items *workitem.Service, plans *planning.Service, hooks crossspacetx.Hooks) *importexport.Service {
	notifications := notification.Writer()
	return importsession.New(tx, items, plans, eventwriter.NewWriter(hooks, projectevents.New(notifications)), notifications)
}
