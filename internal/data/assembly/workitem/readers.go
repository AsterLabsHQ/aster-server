package workitem

import (
	"github.com/google/wire"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
)

// QuerySet binds read-only query ports to the shared transaction manager.
var QuerySet = wire.NewSet(
	queryworkitem.NewService, wire.Bind(new(workitemquery.Reader), new(*queryworkitem.Service)),
)
