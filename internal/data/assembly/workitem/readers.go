package workitem

import (
	"github.com/google/wire"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// QuerySet binds read-only query ports to the shared transaction manager.
var QuerySet = wire.NewSet(
	queryworkitem.NewService, wire.Bind(new(workitemquery.Reader), new(*queryworkitem.Service)),
	NewProjectReader, NewDelegatedReader,
)

func NewHandoverReader() workitemtx.HandoverReader { return queryworkitem.ReadMemberHandoverTx }

func NewDelegatedReader(tx *platformdb.TxManager) workitemquery.DelegatedReader {
	return queryworkitem.NewDelegatedReader(tx, workitem.ReadDetailTx)
}

func NewProjectReader(tx *platformdb.TxManager) workitemquery.ProjectReader {
	return queryworkitem.NewProjectReader(tx, workitem.ReadSprintAccessTx, workitem.ReadHistoryAccessTx, workitem.ReadPresetAccessTx, workitem.ReadMyWorkAccessTx)
}
