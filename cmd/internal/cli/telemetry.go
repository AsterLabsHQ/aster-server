package cli

import (
	"context"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/cmd/internal/process"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/query/backlog"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

func requiresRuntimeSchema(command string) bool {
	switch command {
	case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation", "relay-events", "project-events", "rebuild-event-projection", "search-reindex":
		return true
	default:
		return false
	}
}

func shouldObserveEventBacklog(command string) bool {
	switch command {
	case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "deliver-events", "run-automation", "relay-events", "project-events":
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

func registerBacklogObservers(tel *telemetry.Provider, resources *data.Resources, cfg conf.Config, command string) error {
	if shouldObserveEventBacklog(command) {
		if _, err := tel.RegisterEventBacklogObserver(resources.Events.EventBacklogSnapshot); err != nil {
			return processFailure{operation: "register_event_backlog_metrics", cause: err}
		}
	}
	switch command {
	case "serve", "run-workflow-jobs", "run-file-jobs", "run-media-jobs", "run-automation", "deliver-events":
		var tenants []string
		if !cfg.Worker.MetricTenants.IsEmpty() {
			tenants = strings.Split(cfg.Worker.MetricTenants.Value(), ",")
		}
		if err := tel.RegisterWorkerBacklogObserver(func(ctx context.Context) ([]telemetry.WorkerBacklogSample, error) {
			// Disabled queues currently filter only emitted samples. B3-2b must
			// exclude them from the queries before revoking legacy read access.
			samples, err := backlog.Observe(ctx, resources.DB, tenants)
			return enabledBacklogSamples(samples, cfg.Worker.DisabledQueues), err
		}); err != nil {
			return processFailure{operation: "register_worker_backlog_metrics", cause: err}
		}
	}
	return nil
}

func enabledBacklogSamples(samples []telemetry.WorkerBacklogSample, disabled []string) []telemetry.WorkerBacklogSample {
	if len(disabled) == 0 {
		return samples
	}
	return slices.DeleteFunc(samples, func(sample telemetry.WorkerBacklogSample) bool {
		return slices.Contains(disabled, sample.Queue)
	})
}
