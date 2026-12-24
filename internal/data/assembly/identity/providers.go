// Package identity assembles the identity service data providers.
package identity

import (
	"github.com/google/wire"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	agenttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/agent"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

// AgentSet also serves the work item process, which runs the tools of agents.
var AgentSet = wire.NewSet(
	NewAgentService,
	wire.Bind(new(agentbiz.Repo), new(*agent.Service)),
	wire.Bind(new(agenttx.RunGate), new(*agent.Service)),
)

var ProviderSet = wire.NewSet(
	AgentSet, openplatform.NewService, webhook.NewClient,
	wire.Bind(new(openplatformbiz.Repo), new(*openplatform.Service)),
	wire.Bind(new(openplatformbiz.WebhookVerifier), new(*webhook.Client)),
	wire.Bind(new(workflow.Agent), new(*agent.Service)),
)
