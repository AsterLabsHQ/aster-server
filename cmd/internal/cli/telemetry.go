package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-kratos/kratos/v3/log"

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

func telemetryConfigFromPlatform(role conf.Role, cfg conf.TelemetryConfig) telemetry.Config {
	return telemetry.Config{
		Enabled:             cfg.Enabled,
		ServiceName:         cfg.ServiceName,
		ServiceRole:         string(role),
		OTLPEndpoint:        cfg.OTLPEndpoint,
		OTLPTracesEndpoint:  cfg.OTLPTracesEndpoint,
		OTLPMetricsEndpoint: cfg.OTLPMetricsEndpoint,
		Headers:             cfg.Headers.Value(),
		Insecure:            cfg.Insecure,
		MetricInterval:      cfg.MetricInterval,
		SampleRatio:         cfg.SampleRatio,
		SlowQueryThreshold:  cfg.SlowQueryThreshold,
	}
}

func startTelemetry(processContext context.Context, cfg conf.Config, resources *data.Resources) (*telemetry.Provider, func(), error) {
	platformdb.SetDefaultSlowTxThreshold(cfg.Telemetry.SlowQueryThreshold)
	tel, err := telemetry.Init(processContext, telemetryConfigFromPlatform(cfg.Role, cfg.Telemetry))
	if err != nil {
		return nil, nil, processFailure{operation: "init_telemetry", cause: err}
	}
	shutdown := func() {
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelShutdown()
		if err := tel.Shutdown(shutdownCtx); err != nil {
			log.Warn("telemetry shutdown failed", "event", "telemetry.shutdown_failed", "error_type", fmt.Sprintf("%T", err))
		}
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
			return backlog.Observe(ctx, resources.DB, tenants)
		}); err != nil {
			return processFailure{operation: "register_worker_backlog_metrics", cause: err}
		}
	}
	return nil
}
