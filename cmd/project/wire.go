//go:build wireinject

package main

import (
	"github.com/go-kratos/kratos/v3"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/biz"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	"github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/internal/service"
)

func wireApp(runtime *process.Runtime) (*kratos.App, func(), error) {
	panic(wire.Build(
		wire.FieldsOf(new(*process.Runtime), "Config", "Logger", "Telemetry"),
		data.NewHTTPResources, data.NewHTTPFileStore,
		server.ProjectSet, service.ProviderSet, biz.ProviderSet, data.ProviderSet, projectproviders.ProviderSet,
	))
}
