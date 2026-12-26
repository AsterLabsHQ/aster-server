// Package identity assembles the identity service data providers.
package identity

import (
	"github.com/google/wire"

	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/agents"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

var ProviderSet = wire.NewSet(
	agents.ProviderSet, openplatform.NewService, webhook.NewClient,
	wire.Bind(new(openplatformbiz.Repo), new(*openplatform.Service)),
	wire.Bind(new(openplatformbiz.WebhookVerifier), new(*webhook.Client)),
)
