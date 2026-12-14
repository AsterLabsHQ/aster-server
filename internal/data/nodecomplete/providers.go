package nodecomplete

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
)

// ProviderSet is used by the standalone and inline workflow workers.
var ProviderSet = wire.NewSet(
	New,
	wire.Bind(new(workflow.NodeCompletion), new(*Service)),
)
