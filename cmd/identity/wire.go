//go:build wireinject

package main

import (
	"github.com/go-kratos/kratos/v3"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	identityproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	"github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
)

func wireApp(runtime *process.Runtime) (*kratos.App, func(), error) {
	panic(wire.Build(
		wire.FieldsOf(new(*process.Runtime), "Config", "Logger", "Telemetry", "Lifecycle", "Startup"),
		data.NewHTTPResources,
		server.IdentitySet, data.ProviderSet,
		membership.ProviderSet, identityproviders.ProviderSet,
	))
}

func wireWorker(runtime *process.Runtime) (*kratos.App, func(), error) {
	panic(wire.Build(
		wire.FieldsOf(new(*process.Runtime), "Config", "Logger", "Telemetry", "Lifecycle", "Startup"),
		data.NewHTTPResources, wire.FieldsOf(new(*data.Resources), "Tx"), data.NewHealthCheck,
		worker.ServerSet, wire.Value(worker.Workload{}),
	))
}
