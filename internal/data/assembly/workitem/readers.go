package workitem

import (
	"database/sql"

	"github.com/google/wire"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
)

// QuerySet binds read-only query ports to the shared transaction manager.
var QuerySet = wire.NewSet(
	queryworkitem.NewService, wire.Bind(new(workitemquery.Reader), new(*queryworkitem.Service)),
)

// NewWorkItemQueryReader constructs the read-only work-item query/export service backed by db.
func NewWorkItemQueryReader(db *sql.DB) workitemquery.Reader {
	return queryworkitem.NewService(platformdb.NewTxManager(db))
}
