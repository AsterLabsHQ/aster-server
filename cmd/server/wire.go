//go:build wireinject

package main

import (
	"io"
	"log/slog"

	"github.com/go-kratos/kratos/v3"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/cli"
	"github.com/AsterLabsHQ/aster-server/internal/biz"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	identityproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	insightsproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/insights"
	planningproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning/scheduling"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem/pipeline"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	"github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/internal/service"
)

// wireCLI builds the process logger before parsing configuration.
func wireCLI(output io.Writer, build cli.AppBuilder) *cli.Runner {
	panic(wire.Build(cli.ProviderSet))
}

// wireApp composes the Kratos application from layer-owned provider sets.
func wireApp(cfg conf.Config, resources *data.Resources, store filestore.Store, logger *slog.Logger) (*kratos.App, func(), error) {
	panic(wire.Build(
		server.ProviderSet, service.ProviderSet, biz.ProviderSet,
		data.ProviderSet,
		membership.ProviderSet, pipeline.ProviderSet, scheduling.ProviderSet,
		identityproviders.ProviderSet, insightsproviders.ProviderSet,
		planningproviders.ProviderSet, projectproviders.ProviderSet, workitemproviders.ProviderSet, nodecomplete.ProviderSet,
	))
}
