package telemetry

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// WorkerBacklogSample carries counts per worker and its durable queue state.
type WorkerBacklogSample struct {
	Queue string
	State string
	Count int64
}

type WorkerBacklogProbe func(context.Context) ([]WorkerBacklogSample, error)

func (p *Provider) RegisterWorkerBacklogObserver(probe WorkerBacklogProbe) error {
	if probe == nil {
		return errors.New("telemetry: nil WorkerBacklogProbe")
	}
	if !p.MetricsEnabled() {
		return nil
	}
	meter := p.MeterProvider().Meter(workerInstrumentationScope)
	count, err := meter.Int64ObservableGauge("ones.worker.backlog.count",
		metric.WithDescription("Background work and delivery counts by logical queue and persisted state."),
		metric.WithUnit("{job}"))
	if err != nil {
		return err
	}
	registration, err := meter.RegisterCallback(func(ctx context.Context, observer metric.Observer) error {
		probeCtx, cancel := context.WithTimeout(ctx, backlogProbeTimeout)
		defer cancel()
		samples, err := probe(probeCtx)
		if err != nil {
			return nil
		}
		for _, sample := range samples {
			if !observedWorkerQueue(sample.Queue) {
				continue
			}
			options := metric.WithAttributes(SanitizeMetricAttributes(
				attribute.String(AttrQueue, sample.Queue),
				attribute.String(AttrOutcome, SanitizeLabel(sample.State, "unknown")),
			)...)
			observer.ObserveInt64(count, sample.Count, options)
		}
		return nil
	}, count)
	if err == nil {
		p.trackRegistration(registration)
	}
	return err
}

func observedWorkerQueue(name string) bool {
	switch name {
	case "file_open", "file_seal", "file_verify", "file_expire", "file_gc", "file_reconcile",
		"automation_event", "automation_deadline", "automation_recurring_deadline", "automation_dwell",
		"automation_collection", "automation_metric_digest", "workflow_upgrade", "record_node_intent", "cross_space_sync",
		"cross_project_node_start", "work_item_type_reuse", "record_import", "webhook_delivery", "notification_channel_delivery":
		return true
	default:
		return false
	}
}
