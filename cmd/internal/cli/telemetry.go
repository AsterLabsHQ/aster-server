package cli

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/query/backlog"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

func requiresRuntimeSchema(command string) bool {
	switch command {
	case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation", "relay-events", "relay-messages", "project-events", "rebuild-event-projection", "search-reindex":
		return true
	default:
		return false
	}
}

func startTelemetry(processContext context.Context, cfg conf.Config, resources *data.Resources) (*telemetry.Provider, func(), error) {
	platformdb.SetDefaultSlowTxThreshold(cfg.Telemetry.SlowQueryThreshold)
	tel, shutdown, err := process.StartTelemetry(processContext, cfg)
	if err != nil {
		return nil, nil, processFailure{operation: "init_telemetry", cause: err}
	}
	if _, err := tel.RegisterDBStats(resources.DB, string(cfg.Role)); err != nil {
		shutdown()
		return nil, nil, processFailure{operation: "register_db_metrics", cause: err}
	}

	return tel, shutdown, nil
}

func registerBacklogObservers(tel *telemetry.Provider, resources *data.Resources, cfg conf.Config) error {
	if cfg.Role == conf.RoleRelayEvents {
		if _, err := tel.RegisterEventBacklogObserver(resources.Events.EventBacklogSnapshot); err != nil {
			return processFailure{operation: "register_event_backlog_metrics", cause: err}
		}
		return nil
	}
	err := worker.RegisterLegacyBacklog(cfg, tel, func(ctx context.Context, queues, tenants []string) ([]telemetry.WorkerBacklogSample, error) {
		return backlog.Observe(ctx, resources.DB, queues, tenants)
	})
	if err != nil {
		return processFailure{operation: "register_worker_backlog_metrics", cause: err}
	}
	return nil
}
