//go:build wireinject

package main

import (
	"github.com/go-kratos/kratos/v3"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	insightsproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/insights"
	"github.com/AsterLabsHQ/aster-server/internal/server"
)

func wireApp(runtime *process.Runtime) (*kratos.App, func(), error) {
	panic(wire.Build(
		wire.FieldsOf(new(*process.Runtime), "Config", "Logger", "Telemetry"),
		data.NewHTTPResources,
		server.InsightsSet, data.ProviderSet,
		membership.LookupSet, events.ProducerSet, insightsproviders.ProviderSet,
	))
}
