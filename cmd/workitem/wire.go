//go:build wireinject

package main

import (
	"github.com/go-kratos/kratos/v3"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/biz"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	identityproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning/scheduling"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem/pipeline"
	"github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
	"github.com/AsterLabsHQ/aster-server/internal/service"
)

func wireApp(runtime *process.Runtime) (*kratos.App, func(), error) {
	panic(wire.Build(
		wire.FieldsOf(new(*process.Runtime), "Config", "Logger", "Telemetry", "Lifecycle", "Startup"),
		data.NewHTTPResources, data.NewHTTPFileStore, scheduling.NoCalendarAuthorization,
		server.WorkItemSet, service.ProviderSet, biz.ProviderSet, data.ProviderSet,
		membership.LookupSet, identityproviders.AgentSet, pipeline.ProviderSet, scheduling.ProviderSet, workitemproviders.ProviderSet,
	))
}

func wireWorker(runtime *process.Runtime) (*kratos.App, func(), error) {
	panic(wire.Build(
		wire.FieldsOf(new(*process.Runtime), "Config", "Logger", "Telemetry", "Lifecycle", "Startup"),
		data.NewHTTPResources, wire.FieldsOf(new(*data.Resources), "Tx"), data.NewHealthCheck,
		worker.ServerSet, wire.Value(worker.Workload{}),
	))
}
