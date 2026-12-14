// Package identity assembles the identity service data providers.
package identity

import (
	"github.com/google/wire"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

var ProviderSet = wire.NewSet(
	NewAgentService, openplatform.NewService, webhook.NewClient,
	wire.Bind(new(agentbiz.Repo), new(*agent.Service)),
	wire.Bind(new(openplatformbiz.Repo), new(*openplatform.Service)),
	wire.Bind(new(openplatformbiz.WebhookVerifier), new(*webhook.Client)),
	wire.Bind(new(workflow.Agent), new(*agent.Service)),
)
