// Package agents shares run tools without importing the Open Platform assembly.
package agents

import (
	"github.com/google/wire"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	agenttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/agent"
)

var ToolsSet = wire.NewSet(
	NewAgentService,
	wire.Bind(new(agentbiz.ToolRepo), new(*agent.Service)),
	wire.Bind(new(agenttx.RunGate), new(*agent.Service)),
)

var WorkerSet = wire.NewSet(NewAgentService, wire.Bind(new(workflow.Agent), new(*agent.Service)))

var ProviderSet = wire.NewSet(
	ToolsSet,
	wire.Bind(new(agentbiz.Repo), new(*agent.Service)),
	wire.Bind(new(workflow.Agent), new(*agent.Service)),
)

// NewAgentService wires the same transactional inbox writer for HTTP and workers.
func NewAgentService(tx *platformdb.TxManager) *agent.Service {
	return agent.NewService(tx).WithNotifications(notification.AgentWriter())
}
