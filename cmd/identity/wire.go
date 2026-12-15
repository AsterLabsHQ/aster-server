//go:build wireinject

package main

import (
	"github.com/go-kratos/kratos/v3"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/biz"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	identityproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	"github.com/AsterLabsHQ/aster-server/internal/server"
)

func wireApp(runtime *process.Runtime) (*kratos.App, func(), error) {
	panic(wire.Build(
		wire.FieldsOf(new(*process.Runtime), "Config", "Logger", "Telemetry"),
		data.NewHTTPResources,
		server.IdentitySet, biz.ProviderSet, data.ProviderSet,
		membership.ProviderSet, events.ProducerSet, identityproviders.ProviderSet,
	))
}
