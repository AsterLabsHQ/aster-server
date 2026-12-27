//go:build wireinject

package cli

import (
	"context"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz"
	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	identityproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/agents"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/membership"
	insightsproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/insights"
	planningproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/planning/scheduling"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem/pipeline"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/kafkaevents"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/search"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// Commands share a database lifecycle, then select just the graph they need.
func wireResources(cfg conf.DatabaseConfig) (*data.Resources, func(), error) {
	panic(wire.Build(data.ResourceSet))
}

func wireFileClient(ctx context.Context, cfg conf.Config) (files.Client, error) {
	panic(wire.Build(FileSet))
}

func wireMediaQueues(cfg conf.Config, resources *data.Resources, client files.Client) ([]jobrunner.Queue, error) {
	panic(wire.Build(MediaSet))
}

func wireWorkflowJobs(cfg conf.Config, resources *data.Resources, store filestore.Store) worker.WorkflowRunner {
	panic(wire.Build(
		worker.ProviderSet, biz.ProviderSet, data.ProviderSet, scheduling.NoCalendarAuthorization,
		membership.WorkerSet, agents.WorkerSet, pipeline.NoAgentRuns, pipeline.ProviderSet, scheduling.ProviderSet,
		projectproviders.ProviderSet, workitemproviders.ProviderSet, insightsproviders.ProviderSet, nodecomplete.ProviderSet,
	))
}

func wireAutomation(cfg conf.Config, resources *data.Resources, store filestore.Store) *automation.Service {
	panic(wire.Build(biz.ProviderSet, data.ProviderSet, pipeline.NoAgentRuns, pipeline.NoHandover, pipeline.ProviderSet, projectproviders.ProviderSet))
}

func wireDelivery(cfg conf.Config, resources *data.Resources) ([]jobrunner.Queue, error) {
	panic(wire.Build(
		data.ProviderSet, identityproviders.DeliverySet, projectproviders.DeliverySet, NewDeliveryQueues,
	))
}

func wireEventPublisher(ctx context.Context, cfg kafkaevents.Config) (eventbusbiz.Publisher, func(), error) {
	panic(wire.Build(kafkaevents.ProviderSet))
}

func wireMessagePublisher(ctx context.Context, cfg kafkaevents.Config) (eventbusbiz.MessagePublisher, func(), error) {
	panic(wire.Build(kafkaevents.MessageProviderSet))
}

func wireEventConsumer(ctx context.Context, cfg kafkaevents.Config, projector kafkaevents.Projector) (*kafkaevents.Consumer, func(), error) {
	panic(wire.Build(kafkaevents.ProviderSet))
}

func wireSchema(resources *data.Resources) *SchemaCommands {
	panic(wire.Build(SchemaSet))
}

func wireIdentity(resources *data.Resources) *identity.Service {
	panic(wire.Build(data.ProviderSet, membership.LookupSet))
}

func wireHolidayImporter(resources *data.Resources) *planning.HolidayCalendarService {
	panic(wire.Build(data.ProviderSet, planningproviders.ProviderSet))
}

func wireSearch(resources *data.Resources) *search.Service {
	panic(wire.Build(data.ProviderSet, insightsproviders.ProviderSet))
}
