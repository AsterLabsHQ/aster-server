//go:build wireinject

package main

import (
	"github.com/go-kratos/kratos/v3"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/biz"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	planningproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning"
	"github.com/AsterLabsHQ/aster-server/internal/server"
)

func wireApp(runtime *process.Runtime) (*kratos.App, func(), error) {
	panic(wire.Build(
		wire.FieldsOf(new(*process.Runtime), "Config", "Logger", "Telemetry"),
		data.NewHTTPResources, data.NewHTTPFileStore,
		server.PlanningSet, biz.ProviderSet, data.ProviderSet, planningproviders.ProviderSet,
	))
}
